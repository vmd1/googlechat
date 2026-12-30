package connector

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/simplevent"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow"
	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

const (
	catchUpPageSize     = 100
	defaultCatchUpLimit = 500
	maxCatchUpPages     = 50

	// Room version 12 derives room IDs from the create event, so two rooms
	// made by the bridge bot in the same millisecond get the same ID.
	roomCreationInterval = 500 * time.Millisecond
)

func wantChat(item *proto.WorldItemLite) bool {
	state := item.GetReadState()
	return !state.GetBlocked() && state.GetHideTimestamp() <= 0 &&
		state.GetMembershipState() == proto.MembershipState_MEMBER_JOINED
}

// sync creates rooms for recent chats and bridges anything that was missed
// while not connected. It reports whether something had been missed.
func (c *Client) sync(ctx context.Context) (missed bool) {
	log := zerolog.Ctx(ctx)
	world, err := c.api.PaginatedWorld(ctx, 0)
	if err != nil {
		log.Err(err).Msg("Failed to list chats")
		return false
	}
	c.saveCookies(ctx)
	items := slices.Clone(world.GetWorldItems())
	slices.SortStableFunc(items, func(a, b *proto.WorldItemLite) int {
		return cmp.Compare(b.GetSortTimestamp(), a.GetSortTimestamp())
	})
	var dmMembers []string
	for _, item := range items {
		for _, member := range item.GetDmMembers().GetMembers() {
			dmMembers = append(dmMembers, member.GetId())
		}
	}
	// Fetch the DM users at once rather than one request per chat.
	if _, err = c.getUsers(ctx, dmMembers, false); err != nil {
		log.Err(err).Msg("Failed to get users")
	}
	for i, item := range items {
		if ctx.Err() != nil {
			return
		}
		id := portalID(item.GetGroupId())
		if id == "" || !wantChat(item) {
			continue
		}
		key := c.portalKey(id)
		revision := item.GetGroupRevision().GetTimestamp()
		portal, err := c.main.Bridge.GetExistingPortalByKey(ctx, key)
		if err != nil {
			log.Err(err).Str("portal_id", string(id)).Msg("Failed to get portal")
			continue
		}
		var known int64
		exists := portal != nil && portal.MXID != ""
		if exists {
			known = portal.Metadata.(*PortalMetadata).Revision
			// Shared portals may not have this user in them yet.
			inPortal, err := c.main.Bridge.DB.UserPortal.Get(ctx, c.login.UserLogin, key)
			if err != nil {
				log.Err(err).Msg("Failed to get user portal")
			} else if inPortal != nil && revision <= known {
				continue
			}
		} else if i >= c.main.Config.InitialChatSync {
			continue
		}
		info, group, err := c.fetchChatInfo(ctx, id)
		if err != nil {
			log.Err(err).Str("portal_id", string(id)).Msg("Failed to get chat info")
			continue
		}
		caughtUp := true
		if exists && known > 0 && revision > known && c.main.Bridge.Config.Backfill.Enabled {
			missed = true
			caughtUp = c.catchUp(ctx, item.GetGroupId(), known, revision)
		}
		info.ExtraUpdates = bridgev2.MergeExtraUpdaters(info.ExtraUpdates, func(_ context.Context, portal *bridgev2.Portal) bool {
			meta := portal.Metadata.(*PortalMetadata)
			if !caughtUp || meta.Revision >= revision {
				return false
			}
			meta.Revision = revision
			return true
		})
		if !exists {
			select {
			case <-ctx.Done():
				return
			case <-time.After(roomCreationInterval):
			}
		}
		c.login.QueueRemoteEvent(&simplevent.ChatResync{
			EventMeta: simplevent.EventMeta{
				Type:         bridgev2.RemoteEventChatResync,
				PortalKey:    key,
				CreatePortal: true,
			},
			ChatInfo: info,
		})
		if readTime := group.GetGroup().GetGroupReadState().GetLastReadTime(); exists && readTime > 0 {
			c.queueReceipt(key, c.selfID(), readTime)
		}
	}
	return
}

// catchUp bridges the events between two revisions of a chat.
func (c *Client) catchUp(ctx context.Context, group *proto.GroupId, from, to int64) bool {
	log := zerolog.Ctx(ctx).With().Str("portal_id", string(portalID(group))).Logger()
	limit := c.main.Bridge.Config.Backfill.MaxCatchupMessages
	if limit <= 0 {
		limit = defaultCatchUpLimit
	}
	for range maxCatchUpPages {
		resp, err := c.api.CatchUpGroup(ctx, group, from, to, catchUpPageSize, limit)
		if err != nil {
			log.Err(err).Msg("Failed to catch up")
			return false
		}
		status := resp.GetStatus()
		if status != proto.CatchUpResponse_PAGINATED && status != proto.CatchUpResponse_COMPLETED {
			// Too much was missed, so give up on the gap.
			log.Warn().Stringer("status", status).Msg("Couldn't catch up")
			return true
		}
		previous := from
		for _, multi := range resp.GetEvents() {
			for _, evt := range gchatmeow.SplitEventBodies(multi) {
				if evt.GroupId == nil {
					evt.GroupId = group
				}
				c.handleEvent(ctx, evt)
			}
			from = max(from, multi.GetGroupRevision().GetTimestamp())
		}
		if status == proto.CatchUpResponse_COMPLETED || from == previous {
			return true
		}
	}
	return true
}
