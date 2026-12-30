package connector

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"

	"github.com/rs/zerolog"
	"go.mau.fi/util/variationselector"
	pb "google.golang.org/protobuf/proto"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
	"go.mau.fi/mautrix-googlechat/pkg/msgconv"
)

var (
	errEditAttachments = bridgev2.WrapErrorInStatus(errors.New("messages with attachments can't be edited")).
				WithIsCertain(true).WithSendNotice(true).WithErrorAsMessage()
	errEmptyMessage = bridgev2.WrapErrorInStatus(errors.New("message is empty")).
			WithIsCertain(true).WithSendNotice(true).WithErrorAsMessage()
	errCustomEmoji = bridgev2.WrapErrorInStatus(errors.New("custom emoji reactions aren't supported")).
			WithIsCertain(true).WithSendNotice(true).WithErrorAsMessage()
)

func (c *Client) resolveMatrixMention(ctx context.Context, userID id.UserID) string {
	if ghostID, ok := c.main.Bridge.Matrix.ParseGhostMXID(userID); ok {
		return string(ghostID)
	}
	user, err := c.main.Bridge.GetExistingUserByMXID(ctx, userID)
	if err != nil || user == nil {
		return ""
	}
	if login := user.GetDefaultLogin(); login != nil {
		return string(login.ID)
	}
	return ""
}

// sendTargets decides the topic and reply target of a message.
func sendTargets(meta *PortalMetadata, threadRoot, replyTo *database.Message) (topicID string, reply *database.Message) {
	reply = replyTo
	if meta.ThreadsEnabled {
		if threadRoot != nil {
			return topicOf(threadRoot.Metadata, threadRoot.ThreadRoot, threadRoot.ID), reply
		} else if reply != nil {
			// Replying to a message in a thread puts the message in the thread.
			if topic := topicOf(reply.Metadata, reply.ThreadRoot, reply.ID); topic != string(reply.ID) {
				return topic, nil
			}
		}
		return "", reply
	}
	if reply == nil {
		reply = threadRoot
	}
	return "", reply
}

func (c *Client) HandleMatrixMessage(ctx context.Context, msg *bridgev2.MatrixMessage) (*bridgev2.MatrixMessageResponse, error) {
	portal := msg.Portal
	group, err := groupID(portal.ID)
	if err != nil {
		return nil, err
	}
	var text string
	var annotations []*proto.Annotation
	hasAttachment := false
	switch msg.Content.MsgType {
	case event.MsgText, event.MsgNotice:
		text, annotations = msgconv.ToGChat(ctx, c.parser, msg.Content)
	case event.MsgEmote:
		content := *msg.Content
		content.Format, content.Body = "", "* "+msg.Content.Body
		text, annotations = msgconv.ToGChat(ctx, c.parser, &content)
	case event.MsgImage, event.MsgVideo, event.MsgAudio, event.MsgFile:
		data, err := c.main.Bridge.Bot.DownloadMedia(ctx, msg.Content.URL, msg.Content.File)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", bridgev2.ErrMediaDownloadFailed, err)
		}
		mimeType := msg.Content.GetInfo().MimeType
		if mimeType == "" {
			mimeType = http.DetectContentType(data)
		}
		upload, err := c.api.UploadFile(ctx, data, plainGroupID(portal.ID), msg.Content.GetFileName(), mimeType)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", bridgev2.ErrMediaReuploadFailed, err)
		}
		if msg.Content.GetCaption() != "" {
			text, annotations = msgconv.ToGChat(ctx, c.parser, msg.Content)
		}
		annotations = append(annotations, &proto.Annotation{
			Type:           proto.AnnotationType_UPLOAD_METADATA.Enum(),
			ChipRenderType: proto.Annotation_RENDER.Enum(),
			Metadata:       &proto.Annotation_UploadMetadata{UploadMetadata: upload},
		})
		hasAttachment = true
	default:
		return nil, fmt.Errorf("%w %q", bridgev2.ErrUnsupportedMessageType, msg.Content.MsgType)
	}
	if text == "" && !hasAttachment {
		return nil, errEmptyMessage
	}

	meta := portal.Metadata.(*PortalMetadata)
	topicID, replyTo := sendTargets(meta, msg.ThreadRoot, msg.ReplyTo)
	info := &proto.MessageInfo{AcceptFormatAnnotations: pb.Bool(true)}
	if replyTo != nil {
		replyID, err := messageID(portal.ID, topicOf(replyTo.Metadata, replyTo.ThreadRoot, replyTo.ID), string(replyTo.ID))
		if err != nil {
			return nil, err
		}
		info.ReplyTo = &proto.SendReplyTarget{Id: replyID, CreateTime: pb.Int64(replyTo.Timestamp.UnixMicro())}
	}

	// The echo from the event channel is recognised by the local ID.
	localID := fmt.Sprintf("mautrix-googlechat%%%d", rand.Uint64())
	txnID := networkid.TransactionID(localID)
	msg.AddPendingToIgnore(txnID)
	var remoteID string
	var timestamp int64
	if topicID != "" {
		var resp *proto.CreateMessageResponse
		resp, err = c.api.CreateMessage(ctx, &proto.CreateMessageRequest{
			ParentId: &proto.MessageParentId{Parent: &proto.MessageParentId_TopicId{
				TopicId: &proto.TopicId{GroupId: group, TopicId: &topicID},
			}},
			LocalId:     &localID,
			TextBody:    &text,
			Annotations: annotations,
			MessageInfo: info,
		})
		remoteID, timestamp = resp.GetMessage().GetId().GetMessageId(), resp.GetMessage().GetCreateTime()
	} else {
		var resp *proto.CreateTopicResponse
		resp, err = c.api.CreateTopic(ctx, &proto.CreateTopicRequest{
			GroupId:     group,
			LocalId:     &localID,
			TextBody:    &text,
			HistoryV2:   pb.Bool(true),
			Annotations: annotations,
			MessageInfo: info,
		})
		remoteID, timestamp = resp.GetTopic().GetId().GetTopicId(), resp.GetTopic().GetCreateTimeUsec()
		topicID = remoteID
	}
	if err == nil && remoteID == "" {
		err = errors.New("Google Chat didn't return a message ID")
	}
	if err != nil {
		msg.RemovePending(txnID)
		return nil, err
	}
	dbMsg := &database.Message{
		ID:        networkid.MessageID(remoteID),
		SenderID:  networkid.UserID(c.selfID()),
		Timestamp: micros(timestamp),
		Metadata:  &MessageMetadata{TopicID: topicID, HasAttachments: hasAttachment},
	}
	if topicID != remoteID {
		dbMsg.ThreadRoot = networkid.MessageID(topicID)
	}
	return &bridgev2.MatrixMessageResponse{DB: dbMsg, StreamOrder: timestamp, RemovePending: txnID}, nil
}

func (c *Client) HandleMatrixEdit(ctx context.Context, msg *bridgev2.MatrixEdit) error {
	target := msg.EditTarget
	meta, _ := target.Metadata.(*MessageMetadata)
	if (meta != nil && meta.HasAttachments) || msg.Content.MsgType.IsMedia() {
		return errEditAttachments
	}
	text, annotations := msgconv.ToGChat(ctx, c.parser, msg.Content)
	if text == "" {
		return errEmptyMessage
	}
	targetID, err := messageID(msg.Portal.ID, topicOf(target.Metadata, target.ThreadRoot, target.ID), string(target.ID))
	if err != nil {
		return err
	}
	c.sentEdits.Store(string(target.ID), text)
	resp, err := c.api.EditMessage(ctx, &proto.EditMessageRequest{
		MessageId:   targetID,
		TextBody:    &text,
		Annotations: annotations,
		MessageInfo: &proto.MessageInfo{AcceptFormatAnnotations: pb.Bool(true)},
	})
	if err != nil {
		return err
	}
	if meta != nil {
		meta.LastEditTime = resp.GetMessage().GetLastEditTime()
	}
	return nil
}

func (c *Client) HandleMatrixMessageRemove(ctx context.Context, msg *bridgev2.MatrixMessageRemove) error {
	target := msg.TargetMessage
	targetID, err := messageID(msg.Portal.ID, topicOf(target.Metadata, target.ThreadRoot, target.ID), string(target.ID))
	if err != nil {
		return err
	}
	return c.api.DeleteMessage(ctx, targetID)
}

func (c *Client) PreHandleMatrixReaction(_ context.Context, msg *bridgev2.MatrixReaction) (bridgev2.MatrixReactionPreResponse, error) {
	key := msg.Content.RelatesTo.Key
	if len(key) > 6 && key[:6] == "mxc://" {
		return bridgev2.MatrixReactionPreResponse{}, errCustomEmoji
	}
	emoji := variationselector.Remove(key)
	return bridgev2.MatrixReactionPreResponse{
		SenderID: networkid.UserID(c.selfID()),
		EmojiID:  networkid.EmojiID(emoji),
		Emoji:    emoji,
	}, nil
}

func (c *Client) react(ctx context.Context, portal *bridgev2.Portal, target *database.Message, emoji string, add bool) error {
	targetID, err := messageID(portal.ID, topicOf(target.Metadata, target.ThreadRoot, target.ID), string(target.ID))
	if err != nil {
		return err
	}
	return c.api.UpdateReaction(ctx, targetID, emoji, add)
}

func (c *Client) HandleMatrixReaction(ctx context.Context, msg *bridgev2.MatrixReaction) (*database.Reaction, error) {
	return &database.Reaction{}, c.react(ctx, msg.Portal, msg.TargetMessage, msg.PreHandleResp.Emoji, true)
}

func (c *Client) HandleMatrixReactionRemove(ctx context.Context, msg *bridgev2.MatrixReactionRemove) error {
	target, err := c.main.Bridge.DB.Message.GetLastPartByID(ctx, msg.Portal.Receiver, msg.TargetReaction.MessageID)
	if err != nil {
		return err
	} else if target == nil {
		return errors.New("reaction target not found")
	}
	return c.react(ctx, msg.Portal, target, string(msg.TargetReaction.EmojiID), false)
}

func (c *Client) HandleMatrixReadReceipt(ctx context.Context, msg *bridgev2.MatrixReadReceipt) error {
	group, err := groupID(msg.Portal.ID)
	if err != nil {
		return err
	}
	if msg.ReadUpTo.IsZero() {
		zerolog.Ctx(ctx).Debug().Msg("Read receipt has no timestamp")
		return nil
	}
	return c.api.MarkRead(ctx, group, msg.ReadUpTo.UnixMicro())
}

func (c *Client) HandleMatrixTyping(ctx context.Context, msg *bridgev2.MatrixTyping) error {
	if msg.Type != bridgev2.TypingTypeText {
		return nil
	}
	group, err := groupID(msg.Portal.ID)
	if err != nil {
		return err
	}
	return c.api.SetTyping(ctx, &proto.TypingContext{Context: &proto.TypingContext_GroupId{GroupId: group}}, msg.IsTyping)
}
