// Package msgconv converts messages between Matrix and Google Chat.
package msgconv

import (
	"context"

	"maunium.net/go/mautrix/event"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow"
	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
	"go.mau.fi/mautrix-googlechat/pkg/msgconv/gchatfmt"
	"go.mau.fi/mautrix-googlechat/pkg/msgconv/matrixfmt"
)

// Downloader fetches files from Google.
type Downloader interface {
	Download(ctx context.Context, url string, maxSize int64) (*gchatmeow.Download, error)
}

// MessageConverter converts the messages of one login.
type MessageConverter struct {
	Client      Downloader
	MaxFileSize int64
	// ResolveMention returns the Matrix user for a Google user.
	ResolveMention gchatfmt.MentionResolver
}

// ToGChat converts Matrix text to Google Chat text and annotations.
func ToGChat(ctx context.Context, parser *matrixfmt.HTMLParser, content *event.MessageEventContent) (string, []*proto.Annotation) {
	return matrixfmt.Parse(ctx, parser, content)
}
