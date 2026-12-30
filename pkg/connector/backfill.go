package connector

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

// FetchMessages gets the recent history for a new room. Messages missed by an
// existing room are fetched during sync instead, and Google Chat's API for
// older history isn't known.
func (c *Client) FetchMessages(ctx context.Context, params bridgev2.FetchMessagesParams) (*bridgev2.FetchMessagesResponse, error) {
	resp := &bridgev2.FetchMessagesResponse{Forward: params.Forward}
	if !params.Forward || params.AnchorMessage != nil || params.ThreadRoot != "" {
		return resp, nil
	}
	group, err := groupID(params.Portal.ID)
	if err != nil {
		return nil, err
	}
	topics, err := c.api.ListTopics(ctx, group, params.Count)
	if err != nil {
		return nil, err
	}
	var messages []*proto.Message
	for _, topic := range topics.GetTopics() {
		replies := topic.GetReplies()
		if len(replies) == 0 {
			continue
		}
		meta := params.Portal.Metadata.(*PortalMetadata)
		if meta.ThreadsOnly || topic.GetTopicReadState().GetThreadCreatedUsec() > 0 {
			thread, err := c.api.ListMessages(ctx, topic.GetId(), c.main.Config.ThreadReplyLimit)
			if err != nil {
				zerolog.Ctx(ctx).Err(err).Msg("Failed to get thread replies")
			} else {
				replies = append(replies, thread.GetMessages()...)
			}
		}
		messages = append(messages, replies...)
	}
	slices.SortStableFunc(messages, func(a, b *proto.Message) int {
		return cmp.Compare(a.GetCreateTime(), b.GetCreateTime())
	})
	seen := make(map[string]bool, len(messages))
	for _, msg := range messages {
		msgID := msg.GetId().GetMessageId()
		userID := msg.GetCreator().GetUserId().GetId()
		if msgID == "" || userID == "" || seen[msgID] || msg.GetMessageType() == proto.Message_SYSTEM_MESSAGE || msg.GetDeleteTime() > 0 {
			continue
		}
		seen[msgID] = true
		sender := c.eventSender(userID)
		intent, ok := params.Portal.GetIntentFor(ctx, sender, c.login, bridgev2.RemoteEventBackfill)
		if !ok {
			continue
		}
		converted, err := c.convertMessage(ctx, params.Portal, intent, msg)
		if errors.Is(err, bridgev2.ErrIgnoringRemoteEvent) {
			continue
		} else if err != nil {
			zerolog.Ctx(ctx).Err(err).Str("message_id", msgID).Msg("Failed to convert message")
			continue
		}
		resp.Messages = append(resp.Messages, &bridgev2.BackfillMessage{
			ConvertedMessage: converted,
			Sender:           sender,
			ID:               networkid.MessageID(msgID),
			Timestamp:        micros(msg.GetCreateTime()),
			StreamOrder:      msg.GetCreateTime(),
		})
	}
	if len(resp.Messages) > 0 {
		info, err := c.api.GetGroup(ctx, group)
		if err != nil {
			zerolog.Ctx(ctx).Err(err).Msg("Failed to get read state")
		} else if readTime := info.GetGroup().GetGroupReadState().GetLastReadTime(); readTime > 0 {
			resp.ReadUpTo = micros(readTime)
		}
	}
	return resp, nil
}
