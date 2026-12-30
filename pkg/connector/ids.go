package connector

import (
	"errors"
	"strings"
	"time"

	pb "google.golang.org/protobuf/proto"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

// Portal IDs are "dm:<id>" or "space:<id>", like in the Python bridge.
func portalID(groupID *proto.GroupId) networkid.PortalID {
	if id := groupID.GetDmId().GetDmId(); id != "" {
		return networkid.PortalID("dm:" + id)
	} else if id = groupID.GetSpaceId().GetSpaceId(); id != "" {
		return networkid.PortalID("space:" + id)
	}
	return ""
}

func groupID(portal networkid.PortalID) (*proto.GroupId, error) {
	kind, id, _ := strings.Cut(string(portal), ":")
	switch {
	case kind == "dm" && id != "":
		return &proto.GroupId{Id: &proto.GroupId_DmId{DmId: &proto.DmId{DmId: &id}}}, nil
	case kind == "space" && id != "":
		return &proto.GroupId{Id: &proto.GroupId_SpaceId{SpaceId: &proto.SpaceId{SpaceId: &id}}}, nil
	}
	return nil, errors.New("invalid portal ID")
}

func plainGroupID(portal networkid.PortalID) string {
	_, id, _ := strings.Cut(string(portal), ":")
	return id
}

func isDM(portal networkid.PortalID) bool {
	return strings.HasPrefix(string(portal), "dm:")
}

func messageID(portal networkid.PortalID, topicID, msgID string) (*proto.MessageId, error) {
	group, err := groupID(portal)
	if err != nil {
		return nil, err
	}
	return &proto.MessageId{
		ParentId: &proto.MessageParentId{Parent: &proto.MessageParentId_TopicId{
			TopicId: &proto.TopicId{GroupId: group, TopicId: &topicID},
		}},
		MessageId: pb.String(msgID),
	}, nil
}

// topicOf returns the ID of the topic (thread) a bridged message is in.
func topicOf(meta any, threadRoot, msgID networkid.MessageID) string {
	if m, ok := meta.(*MessageMetadata); ok && m.TopicID != "" {
		return m.TopicID
	} else if threadRoot != "" {
		return string(threadRoot)
	}
	return string(msgID)
}

func (c *Client) portalKey(id networkid.PortalID) networkid.PortalKey {
	key := networkid.PortalKey{ID: id}
	if isDM(id) || c.main.Bridge.Config.SplitPortals {
		key.Receiver = c.login.ID
	}
	return key
}

func (c *Client) selfID() string {
	return string(c.login.ID)
}

func (c *Client) eventSender(userID string) bridgev2.EventSender {
	return bridgev2.EventSender{
		IsFromMe:    userID == c.selfID(),
		SenderLogin: networkid.UserLoginID(userID),
		Sender:      networkid.UserID(userID),
	}
}

func micros(ts int64) time.Time {
	if ts <= 0 {
		return time.Time{}
	}
	return time.UnixMicro(ts)
}
