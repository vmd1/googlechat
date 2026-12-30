package matrixfmt_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	pb "google.golang.org/protobuf/proto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
	"go.mau.fi/mautrix-googlechat/pkg/msgconv/gchatfmt"
	"go.mau.fi/mautrix-googlechat/pkg/msgconv/matrixfmt"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name string
		in   string
		out  string
		ent  []*proto.Annotation
	}{
		{name: "Plain", in: "Hello, World!", out: "Hello, World!"},
		{name: "Bold", in: "a <strong>b</strong> c", out: "a b c",
			ent: []*proto.Annotation{
				gchatfmt.MakeAnnotation(2, 1, proto.FormatMetadata_BOLD),
			},
		},
		{name: "Underline", in: "<u>b</u>", out: "b",
			ent: []*proto.Annotation{gchatfmt.MakeAnnotation(0, 1, proto.FormatMetadata_UNDERLINE)},
		},
		{name: "Link", in: `see <a href="https://example.com">this</a>`, out: "see this",
			ent: []*proto.Annotation{gchatfmt.MakeAnnotationFromMetadata(proto.AnnotationType_URL, 4, 4,
				matrixfmt.Link{URL: "https://example.com"}.Proto())},
		},
		{name: "Room mention", in: "hi @room", out: "hi @all",
			ent: []*proto.Annotation{gchatfmt.MakeAnnotationFromMetadata(proto.AnnotationType_USER_MENTION, 3, 4,
				matrixfmt.MentionAll{}.Proto())},
		},
		{name: "User mention", in: `<a href="https://matrix.to/#/@googlechat_1:example.com">Alice</a>`, out: "@Alice",
			ent: []*proto.Annotation{gchatfmt.MakeAnnotationFromMetadata(proto.AnnotationType_USER_MENTION, 0, 6,
				matrixfmt.Mention{ID: "1"}.Proto())},
		},
	}

	parser := &matrixfmt.HTMLParser{GetUIDFromMXID: func(context.Context, id.UserID) string { return "1" }}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed, entities := matrixfmt.Parse(context.TODO(), parser, &event.MessageEventContent{
				Mentions:      &event.Mentions{Room: true, UserIDs: []id.UserID{"@googlechat_1:example.com"}},
				Format:        event.FormatHTML,
				FormattedBody: test.in,
			})
			assert.Equal(t, test.out, parsed)
			require.Len(t, entities, len(test.ent))
			for i := range entities {
				assert.True(t, pb.Equal(test.ent[i], entities[i]), "%v != %v", test.ent[i], entities[i])
			}
		})
	}
}
