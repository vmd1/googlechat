package connector

import (
	"context"

	"go.mau.fi/util/ptr"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/event"
)

// The web client refuses longer messages.
const maxTextLength = 12000

func (c *Client) roomFeatures() *event.RoomFeatures {
	media := func(mimeTypes ...string) *event.FileFeatures {
		features := &event.FileFeatures{
			MimeTypes:        map[string]event.CapabilitySupportLevel{},
			Caption:          event.CapLevelFullySupported,
			MaxCaptionLength: maxTextLength,
			MaxSize:          c.main.maxFileSize,
		}
		for _, mimeType := range mimeTypes {
			features.MimeTypes[mimeType] = event.CapLevelFullySupported
		}
		return features
	}
	return &event.RoomFeatures{
		ID: "fi.mau.googlechat.capabilities.2026_12_30",
		Formatting: event.FormattingFeatureMap{
			event.FmtBold:          event.CapLevelFullySupported,
			event.FmtItalic:        event.CapLevelFullySupported,
			event.FmtUnderline:     event.CapLevelFullySupported,
			event.FmtStrikethrough: event.CapLevelFullySupported,
			event.FmtInlineCode:    event.CapLevelFullySupported,
			event.FmtCodeBlock:     event.CapLevelFullySupported,
			event.FmtUserLink:      event.CapLevelFullySupported,
			event.FmtAtRoomMention: event.CapLevelFullySupported,
			event.FmtInlineLink:    event.CapLevelFullySupported,
			event.FmtUnorderedList: event.CapLevelPartialSupport,
			event.FmtOrderedList:   event.CapLevelPartialSupport,
			event.FmtBlockquote:    event.CapLevelPartialSupport,
			event.FmtHeaders:       event.CapLevelPartialSupport,
		},
		File: event.FileFeatureMap{
			event.MsgImage: media("image/png", "image/jpeg", "image/gif", "image/webp"),
			event.MsgVideo: media("*/*"),
			event.MsgAudio: media("*/*"),
			event.MsgFile:  media("*/*"),
		},
		MaxTextLength:       maxTextLength,
		Reply:               event.CapLevelFullySupported,
		Edit:                event.CapLevelFullySupported,
		Delete:              event.CapLevelFullySupported,
		Reaction:            event.CapLevelFullySupported,
		ReadReceipts:        true,
		TypingNotifications: true,
	}
}

func (c *Client) GetCapabilities(_ context.Context, portal *bridgev2.Portal) *event.RoomFeatures {
	features := c.roomFeatures()
	if meta, ok := portal.Metadata.(*PortalMetadata); ok && meta.ThreadsEnabled {
		features = ptr.Clone(features)
		features.ID += "+threads"
		features.Thread = event.CapLevelFullySupported
	}
	return features
}
