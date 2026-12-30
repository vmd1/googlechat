package connector

import (
	"context"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/variationselector"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

const typingTimeout = 6 * time.Second

func (c *Client) queue(evt bridgev2.RemoteEvent) {
	c.login.QueueRemoteEvent(evt)
}

func eventGroupID(evt *proto.Event) *proto.GroupId {
	body := evt.GetBody()
	if typing := body.GetTypingStateChanged(); typing != nil {
		if group := typing.GetContext().GetGroupId(); group != nil {
			return group
		}
		return typing.GetContext().GetTopicId().GetGroupId()
	}
	if group := evt.GetGroupId(); group != nil {
		return group
	} else if receipts := body.GetReadReceiptChanged(); receipts != nil {
		return receipts.GetGroupId()
	}
	return body.GetGroupViewed().GetGroupId()
}

// handleEvent turns a Google Chat event into bridge events.
func (c *Client) handleEvent(ctx context.Context, evt *proto.Event) {
	portal := portalID(eventGroupID(evt))
	if portal == "" {
		return
	}
	key := c.portalKey(portal)
	revision := evt.GetGroupRevision().GetTimestamp()
	meta := func(typ bridgev2.RemoteEventType, sender string, ts int64) simplevent.EventMeta {
		m := simplevent.EventMeta{
			Type:        typ,
			PortalKey:   key,
			Timestamp:   micros(ts),
			StreamOrder: ts,
			LogContext: func(z zerolog.Context) zerolog.Context {
				return z.Str("sender_id", sender).Int64("gc_timestamp", ts)
			},
		}
		if sender != "" {
			m.Sender = c.eventSender(sender)
		}
		if revision > 0 {
			m.PostHandleFunc = func(ctx context.Context, portal *bridgev2.Portal) {
				metadata := portal.Metadata.(*PortalMetadata)
				if portal.MXID != "" && revision > metadata.Revision {
					metadata.Revision = revision
					if err := portal.Save(ctx); err != nil {
						zerolog.Ctx(ctx).Err(err).Msg("Failed to save portal revision")
					}
				}
			}
		}
		return m
	}

	switch body := evt.GetBody().GetType().(type) {
	case *proto.Event_EventBody_MessagePosted:
		msg := body.MessagePosted.GetMessage()
		c.handleMessage(ctx, msg, evt.GetBody().GetEventType() == proto.Event_MESSAGE_UPDATED || evt.GetType() == proto.Event_MESSAGE_UPDATED, meta)
	case *proto.Event_EventBody_MessageDeleted:
		deleted := body.MessageDeleted
		c.queue(&simplevent.MessageRemove{
			EventMeta:     meta(bridgev2.RemoteEventMessageRemove, "", deleted.GetTimestamp()),
			TargetMessage: networkid.MessageID(deleted.GetMessageId().GetMessageId()),
		})
	case *proto.Event_EventBody_MessageReaction:
		reaction := body.MessageReaction
		emoji := reaction.GetEmoji().GetUnicode()
		if emoji == "" {
			// Custom emoji aren't supported.
			return
		}
		typ := bridgev2.RemoteEventReaction
		if reaction.GetType() == proto.MessageReactionEvent_REMOVE {
			typ = bridgev2.RemoteEventReactionRemove
		}
		c.queue(&simplevent.Reaction{
			EventMeta:     meta(typ, reaction.GetUserId().GetId(), reaction.GetTimestamp()),
			TargetMessage: networkid.MessageID(reaction.GetMessageId().GetMessageId()),
			EmojiID:       networkid.EmojiID(variationselector.Remove(emoji)),
			Emoji:         variationselector.Add(emoji),
		})
	case *proto.Event_EventBody_ReadReceiptChanged:
		for _, receipt := range body.ReadReceiptChanged.GetReadReceiptSet().GetReadReceipts() {
			c.queueReceipt(key, receipt.GetUser().GetUserId().GetId(), receipt.GetReadTimeMicros())
		}
	case *proto.Event_EventBody_GroupViewed:
		c.queueReceipt(key, c.selfID(), body.GroupViewed.GetViewTime())
	case *proto.Event_EventBody_TypingStateChanged:
		typing := body.TypingStateChanged
		userID := typing.GetUserId().GetId()
		if userID == "" || userID == c.selfID() {
			return
		}
		timeout := typingTimeout
		if typing.GetState() != proto.TypingState_TYPING {
			timeout = 0
		}
		c.queue(&simplevent.Typing{
			EventMeta: meta(bridgev2.RemoteEventTyping, userID, 0),
			Timeout:   timeout,
		})
	case *proto.Event_EventBody_MembershipChanged:
		membership := body.MembershipChanged.GetNewMembership()
		userID := membership.GetId().GetMemberId().GetUserId().GetId()
		var change event.Membership
		switch membership.GetMembershipState() {
		case proto.MembershipState_MEMBER_JOINED:
			change = event.MembershipJoin
		case proto.MembershipState_MEMBER_INVITED:
			change = event.MembershipInvite
		case proto.MembershipState_MEMBER_NOT_A_MEMBER:
			change = event.MembershipLeave
		default:
			return
		}
		c.queueMemberChange(ctx, meta(bridgev2.RemoteEventChatInfoChange, "", revision), []string{userID}, change)
	case *proto.Event_EventBody_GroupUpdated:
		updated := body.GroupUpdated.GetNew()
		if updated == nil || isDM(portal) {
			return
		}
		info := &bridgev2.ChatInfo{Avatar: c.avatar(updated.GetAvatarUrl())}
		if name := updated.GetName(); name != "" {
			info.Name = &name
		}
		if details := updated.GetGroupDetails(); details != nil {
			topic := details.GetDescription()
			info.Topic = &topic
		}
		if info.Name == nil && info.Topic == nil && info.Avatar == nil {
			return
		}
		c.queue(&simplevent.ChatInfoChange{
			EventMeta:      meta(bridgev2.RemoteEventChatInfoChange, "", revision),
			ChatInfoChange: &bridgev2.ChatInfoChange{ChatInfo: info},
		})
	}
}

func (c *Client) queueReceipt(key networkid.PortalKey, userID string, readTime int64) {
	if userID == "" || readTime <= 0 {
		return
	}
	c.queue(&simplevent.Receipt{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventReadReceipt,
			PortalKey: key,
			Sender:    c.eventSender(userID),
			Timestamp: micros(readTime),
		},
		ReadUpTo: micros(readTime),
	})
}

func (c *Client) queueMemberChange(ctx context.Context, meta simplevent.EventMeta, userIDs []string, membership event.Membership) {
	users, err := c.getUsers(ctx, userIDs, false)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to get changed members")
	}
	members := bridgev2.ChatMemberMap{}
	for _, userID := range userIDs {
		if userID == "" {
			continue
		}
		members.Set(bridgev2.ChatMember{
			EventSender: c.eventSender(userID),
			Membership:  membership,
			UserInfo:    c.userInfo(users[userID]),
		})
	}
	if len(members) == 0 {
		return
	}
	c.queue(&simplevent.ChatInfoChange{
		EventMeta: meta,
		ChatInfoChange: &bridgev2.ChatInfoChange{
			MemberChanges: &bridgev2.ChatMemberList{MemberMap: members},
		},
	})
}

type metaFunc func(typ bridgev2.RemoteEventType, sender string, ts int64) simplevent.EventMeta

// handleSystemMessage handles the messages which describe changes to a chat.
// It returns false if the message should be bridged as a normal one.
func (c *Client) handleSystemMessage(ctx context.Context, msg *proto.Message, meta metaFunc) bool {
	if msg.GetMessageType() != proto.Message_SYSTEM_MESSAGE || len(msg.GetAnnotations()) != 1 {
		return false
	}
	eventMeta := meta(bridgev2.RemoteEventChatInfoChange, msg.GetCreator().GetUserId().GetId(), msg.GetCreateTime())
	switch update := msg.GetAnnotations()[0].GetMetadata().(type) {
	case *proto.Annotation_RoomUpdated:
		info := &bridgev2.ChatInfo{}
		if name := update.RoomUpdated.GetRenameMetadata().GetNewName(); name != "" {
			info.Name = &name
		} else if details := update.RoomUpdated.GetGroupDetailsMetadata(); details != nil {
			topic := details.GetNewGroupDetails().GetDescription()
			info.Topic = &topic
		} else {
			return false
		}
		c.queue(&simplevent.ChatInfoChange{EventMeta: eventMeta, ChatInfoChange: &bridgev2.ChatInfoChange{ChatInfo: info}})
	case *proto.Annotation_MembershipChanged:
		var userIDs []string
		for _, member := range update.MembershipChanged.GetAffectedMembers() {
			userIDs = append(userIDs, member.GetUserId().GetId())
		}
		var membership event.Membership
		switch update.MembershipChanged.GetType() {
		case proto.MembershipChangedMetadata_JOINED, proto.MembershipChangedMetadata_ADDED, proto.MembershipChangedMetadata_BOT_ADDED:
			membership = event.MembershipJoin
		case proto.MembershipChangedMetadata_INVITED:
			membership = event.MembershipInvite
		case proto.MembershipChangedMetadata_LEFT, proto.MembershipChangedMetadata_REMOVED,
			proto.MembershipChangedMetadata_BOT_REMOVED, proto.MembershipChangedMetadata_KICKED_DUE_TO_OTR_CONFLICT:
			membership = event.MembershipLeave
		default:
			return true
		}
		c.queueMemberChange(ctx, eventMeta, userIDs, membership)
	default:
		return false
	}
	return true
}

func (c *Client) handleMessage(ctx context.Context, msg *proto.Message, isEdit bool, meta metaFunc) {
	msgID := msg.GetId().GetMessageId()
	sender := msg.GetCreator().GetUserId().GetId()
	if msgID == "" || sender == "" {
		return
	}
	if !isEdit {
		if c.handleSystemMessage(ctx, msg, meta) {
			return
		}
		eventMeta := meta(bridgev2.RemoteEventMessage, sender, msg.GetCreateTime())
		eventMeta.CreatePortal = true
		c.queue(&simplevent.Message[*proto.Message]{
			EventMeta:     eventMeta,
			ID:            networkid.MessageID(msgID),
			TransactionID: networkid.TransactionID(msg.GetLocalId()),
			Data:          msg,
			ConvertMessageFunc: func(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *proto.Message) (*bridgev2.ConvertedMessage, error) {
				return c.convertMessage(ctx, portal, intent, msg)
			},
		})
		return
	}
	if sent, ok := c.sentEdits.Load(msgID); ok && sender == c.selfID() && sent == msg.GetTextBody() {
		return
	}
	editTime := msg.GetLastEditTime()
	if editTime == 0 {
		editTime = msg.GetLastUpdateTime()
	}
	c.queue(&simplevent.Message[*proto.Message]{
		EventMeta:       meta(bridgev2.RemoteEventEdit, sender, editTime),
		ID:              networkid.MessageID(msgID),
		TargetMessage:   networkid.MessageID(msgID),
		Data:            msg,
		ConvertEditFunc: c.convertEdit,
	})
}

func messageMetadata(msg *proto.Message) *MessageMetadata {
	topic := msg.GetId().GetParentId().GetTopicId().GetTopicId()
	if topic == "" {
		topic = msg.GetId().GetMessageId()
	}
	meta := &MessageMetadata{TopicID: topic, LastEditTime: msg.GetLastEditTime()}
	for _, annotation := range msg.GetAnnotations() {
		if annotation.GetUploadMetadata() != nil {
			meta.HasAttachments = true
		}
	}
	return meta
}

func (c *Client) convertMessage(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *proto.Message) (*bridgev2.ConvertedMessage, error) {
	converted, err := c.msgConv.ToMatrix(ctx, portal, intent, msg)
	if err != nil {
		return nil, err
	}
	for _, part := range converted.Parts {
		part.DBMetadata = messageMetadata(msg)
	}
	return converted, nil
}

// convertEdit updates the text of a message. Attachments can't be changed in
// Google Chat, so the other parts are left alone.
func (c *Client) convertEdit(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, existing []*database.Message, msg *proto.Message) (*bridgev2.ConvertedEdit, error) {
	if len(existing) == 0 {
		return nil, bridgev2.ErrIgnoringRemoteEvent
	}
	editTime := msg.GetLastEditTime()
	for _, part := range existing {
		if meta, ok := part.Metadata.(*MessageMetadata); ok && editTime != 0 && meta.LastEditTime >= editTime {
			return nil, bridgev2.ErrIgnoringRemoteEvent
		}
	}
	textOnly := msg
	if msg.GetTextBody() == "" {
		return nil, bridgev2.ErrIgnoringRemoteEvent
	}
	// Don't download the files again.
	converted, err := c.msgConv.ToMatrix(ctx, portal, intent, &proto.Message{
		Id:          textOnly.Id,
		TextBody:    textOnly.TextBody,
		Annotations: textAnnotations(textOnly.GetAnnotations()),
	})
	if err != nil {
		return nil, err
	}
	content := converted.Parts[0].Content
	var target *database.Message
	for _, part := range existing {
		if part.PartID == "" {
			target = part
		}
	}
	if target == nil {
		return nil, bridgev2.ErrIgnoringRemoteEvent
	}
	if meta, ok := target.Metadata.(*MessageMetadata); ok {
		meta.LastEditTime = editTime
		// A text with one attachment was merged into a caption, which has to
		// be edited as such.
		if meta.HasAttachments && len(existing) == 1 {
			original, err := c.msgConv.ToMatrix(ctx, portal, intent, msg)
			if err != nil {
				return nil, err
			}
			content = original.Parts[0].Content
		}
	}
	return &bridgev2.ConvertedEdit{ModifiedParts: []*bridgev2.ConvertedEditPart{{
		Part:    target,
		Type:    event.EventMessage,
		Content: content,
	}}}, nil
}

func textAnnotations(annotations []*proto.Annotation) (out []*proto.Annotation) {
	for _, annotation := range annotations {
		if annotation.GetChipRenderType() == proto.Annotation_DO_NOT_RENDER && annotation.GetUploadMetadata() == nil {
			out = append(out, annotation)
		}
	}
	return
}

func (c *Client) resolveGoogleMention(ctx context.Context, userID string) id.UserID {
	if userID == "" {
		return ""
	}
	if login := c.main.Bridge.GetCachedUserLoginByID(networkid.UserLoginID(userID)); login != nil {
		return login.UserMXID
	}
	ghost, err := c.main.Bridge.GetGhostByID(ctx, networkid.UserID(userID))
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to get mentioned ghost")
		return ""
	}
	return ghost.Intent.GetMXID()
}
