package connector

import (
	"context"
	"errors"
	"fmt"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

// getUsers returns user profiles, fetching the ones which aren't cached.
func (c *Client) getUsers(ctx context.Context, ids []string, refresh bool) (map[string]*proto.User, error) {
	c.usersLock.Lock()
	defer c.usersLock.Unlock()
	var fetch []string
	for _, id := range ids {
		if id != "" && (refresh || c.users[id] == nil) {
			fetch = append(fetch, id)
		}
	}
	for start := 0; start < len(fetch); start += 100 {
		users, err := c.api.GetMembers(ctx, fetch[start:min(start+100, len(fetch))]...)
		if err != nil {
			return nil, err
		}
		for _, user := range users {
			c.users[user.GetUserId().GetId()] = user
		}
	}
	found := make(map[string]*proto.User, len(ids))
	for _, id := range ids {
		if user := c.users[id]; user != nil {
			found[id] = user
		}
	}
	return found, nil
}

func (c *Client) userInfo(user *proto.User) *bridgev2.UserInfo {
	if user == nil {
		return nil
	}
	info := &bridgev2.UserInfo{}
	name := c.main.Config.FormatDisplayname(DisplaynameParams{
		FullName:  user.GetName(),
		FirstName: user.GetFirstName(),
		LastName:  user.GetLastName(),
		Email:     user.GetEmail(),
	})
	if name != "" {
		info.Name = &name
	}
	if email := user.GetEmail(); email != "" {
		info.Identifiers = []string{"mailto:" + email}
	}
	if user.GetUserId().Type != nil {
		isBot := user.GetUserId().GetType() == proto.UserType_BOT
		info.IsBot = &isBot
	}
	info.Avatar = c.avatar(user.GetAvatarUrl())
	return info
}

func (c *Client) avatar(url string) *bridgev2.Avatar {
	if url == "" {
		return nil
	}
	return &bridgev2.Avatar{
		ID: networkid.AvatarID(url),
		Get: func(ctx context.Context) ([]byte, error) {
			file, err := c.api.Download(ctx, url, c.main.maxFileSize)
			if err != nil {
				return nil, err
			}
			return file.Data, nil
		},
	}
}

func (c *Client) GetUserInfo(ctx context.Context, ghost *bridgev2.Ghost) (*bridgev2.UserInfo, error) {
	users, err := c.getUsers(ctx, []string{string(ghost.ID)}, false)
	if err != nil {
		return nil, err
	}
	return c.userInfo(users[string(ghost.ID)]), nil
}

func (c *Client) IsThisUser(_ context.Context, userID networkid.UserID) bool {
	return string(userID) == c.selfID()
}

func (c *Client) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	info, _, err := c.fetchChatInfo(ctx, portal.ID)
	return info, err
}

// fetchChatInfo returns the chat info and the group it was made from.
func (c *Client) fetchChatInfo(ctx context.Context, portal networkid.PortalID) (*bridgev2.ChatInfo, *proto.GetGroupResponse, error) {
	group, err := groupID(portal)
	if err != nil {
		return nil, nil, err
	}
	resp, err := c.api.GetGroup(ctx, group)
	if err != nil {
		return nil, nil, err
	}
	var userIDs []string
	memberships := make(map[string]proto.MembershipState)
	for _, membership := range resp.GetMemberships() {
		userID := membership.GetId().GetMemberId().GetUserId().GetId()
		if userID != "" {
			userIDs = append(userIDs, userID)
			memberships[userID] = membership.GetMembershipState()
		}
	}
	if len(userIDs) == 0 {
		return nil, nil, errors.New("chat has no members")
	}
	users, err := c.getUsers(ctx, userIDs, false)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get members: %w", err)
	}
	return c.makeChatInfo(portal, resp.GetGroup(), userIDs, memberships, users), resp, nil
}

func (c *Client) makeChatInfo(portal networkid.PortalID, group *proto.Group, userIDs []string, memberships map[string]proto.MembershipState, users map[string]*proto.User) *bridgev2.ChatInfo {
	members := &bridgev2.ChatMemberList{IsFull: true, MemberMap: bridgev2.ChatMemberMap{}, ExcludeChangesFromTimeline: true}
	members.MemberMap.Set(bridgev2.ChatMember{EventSender: c.eventSender(c.selfID()), Membership: event.MembershipJoin})
	var others []string
	for _, userID := range userIDs {
		membership := event.MembershipJoin
		switch memberships[userID] {
		case proto.MembershipState_MEMBER_INVITED:
			membership = event.MembershipInvite
		case proto.MembershipState_MEMBER_NOT_A_MEMBER:
			continue
		}
		if userID != c.selfID() {
			others = append(others, userID)
		}
		members.MemberMap.Set(bridgev2.ChatMember{
			EventSender: c.eventSender(userID),
			Membership:  membership,
			UserInfo:    c.userInfo(users[userID]),
		})
	}
	roomType := database.RoomTypeDefault
	info := &bridgev2.ChatInfo{
		Members:     members,
		Type:        &roomType,
		CanBackfill: true,
	}
	if isDM(portal) && len(others) <= 1 {
		// The name and avatar come from the other user.
		roomType = database.RoomTypeDM
		members.OtherUserID = networkid.UserID(c.selfID())
		if len(others) == 1 {
			members.OtherUserID = networkid.UserID(others[0])
		}
	} else {
		if isDM(portal) {
			roomType = database.RoomTypeGroupDM
		}
		if name := group.GetName(); name != "" {
			info.Name = &name
		}
		if !isDM(portal) {
			topic := group.GetGroupDetails().GetDescription()
			info.Topic = &topic
		}
		info.Avatar = c.avatar(group.GetAvatarUrl())
	}
	_, threadsOnly := group.GetThreadedModel().(*proto.Group_ThreadedGroup_)
	threadsEnabled := threadsOnly || group.GetFlatThreadsEnabled()
	info.ExtraUpdates = func(_ context.Context, portal *bridgev2.Portal) bool {
		meta := portal.Metadata.(*PortalMetadata)
		changed := meta.ThreadsOnly != threadsOnly || meta.ThreadsEnabled != threadsEnabled
		meta.ThreadsOnly, meta.ThreadsEnabled = threadsOnly, threadsEnabled
		return changed
	}
	return info
}

func (c *Client) ResolveIdentifier(ctx context.Context, identifier string, createChat bool) (*bridgev2.ResolveIdentifierResponse, error) {
	userID := networkid.UserID(identifier)
	if !c.main.ValidateUserID(userID) {
		return nil, fmt.Errorf("%w: the identifier must be a numeric Google user ID", bridgev2.ErrResolveIdentifierTryNext)
	}
	users, err := c.getUsers(ctx, []string{identifier}, false)
	if err != nil {
		return nil, err
	} else if users[identifier] == nil {
		return nil, nil
	}
	ghost, err := c.main.Bridge.GetGhostByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	resp := &bridgev2.ResolveIdentifierResponse{
		UserID:   userID,
		Ghost:    ghost,
		UserInfo: c.userInfo(users[identifier]),
	}
	portals, err := c.main.Bridge.GetDMPortalsWith(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, portal := range portals {
		if portal.Receiver == c.login.ID {
			resp.Chat = &bridgev2.CreateChatResponse{PortalKey: portal.PortalKey, Portal: portal}
		}
	}
	if resp.Chat == nil && createChat {
		return nil, errors.New("starting new chats isn't supported, start it in Google Chat first")
	}
	return resp, nil
}
