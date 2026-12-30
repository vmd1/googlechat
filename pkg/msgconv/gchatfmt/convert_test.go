package gchatfmt_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	pb "google.golang.org/protobuf/proto"
	"maunium.net/go/mautrix/id"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
	"go.mau.fi/mautrix-googlechat/pkg/msgconv/gchatfmt"
)

func link(start, length int32, target string) *proto.Annotation {
	return gchatfmt.MakeAnnotationFromMetadata(proto.AnnotationType_URL, start, length, &proto.Annotation_UrlMetadata{
		UrlMetadata: &proto.UrlMetadata{Url: &proto.Url{Url: pb.String(target)}},
	})
}

func mention(start, length int32, typ proto.UserMentionMetadata_Type, userID string) *proto.Annotation {
	return gchatfmt.MakeAnnotationFromMetadata(proto.AnnotationType_USER_MENTION, start, length, &proto.Annotation_UserMentionMetadata{
		UserMentionMetadata: &proto.UserMentionMetadata{Type: typ.Enum(), Id: &proto.UserId{Id: pb.String(userID)}},
	})
}

func TestParse(t *testing.T) {
	tests := []struct {
		name string
		text string
		ann  []*proto.Annotation
		html string
	}{
		{name: "plain", text: "Hello world!"},
		{
			name: "styles",
			text: "a b i s u z",
			ann: []*proto.Annotation{
				gchatfmt.MakeAnnotation(2, 1, proto.FormatMetadata_BOLD),
				gchatfmt.MakeAnnotation(4, 1, proto.FormatMetadata_ITALIC),
				gchatfmt.MakeAnnotation(6, 1, proto.FormatMetadata_STRIKE),
				gchatfmt.MakeAnnotation(8, 1, proto.FormatMetadata_UNDERLINE),
			},
			html: "a <strong>b</strong> <em>i</em> <del>s</del> <u>u</u> z",
		},
		{
			name: "offsets are UTF-16",
			text: "🎆 a b z",
			ann:  []*proto.Annotation{gchatfmt.MakeAnnotation(5, 1, proto.FormatMetadata_BOLD)},
			html: "🎆 a <strong>b</strong> z",
		},
		{
			name: "overlapping ranges are split",
			text: "abcdef",
			ann: []*proto.Annotation{
				gchatfmt.MakeAnnotation(0, 4, proto.FormatMetadata_BOLD),
				gchatfmt.MakeAnnotation(2, 4, proto.FormatMetadata_ITALIC),
			},
			html: "<strong>ab<em>cd</em></strong><em>ef</em>",
		},
		{
			name: "list",
			text: "one\ntwo",
			ann: []*proto.Annotation{
				gchatfmt.MakeAnnotation(0, 4, proto.FormatMetadata_BULLETED_LIST_ITEM),
				gchatfmt.MakeAnnotation(0, 7, proto.FormatMetadata_BULLETED_LIST),
				gchatfmt.MakeAnnotation(4, 3, proto.FormatMetadata_BULLETED_LIST_ITEM),
			},
			html: "<ul><li>one<br/></li><li>two</li></ul>",
		},
		{
			name: "newlines are kept in code blocks",
			text: "x\ny\nz",
			ann:  []*proto.Annotation{gchatfmt.MakeAnnotation(2, 3, proto.FormatMetadata_MONOSPACE_BLOCK)},
			html: "x<br/><pre><code>y\nz</code></pre>",
		},
		{
			name: "links and escaping",
			text: "<b> here",
			ann:  []*proto.Annotation{link(4, 4, `https://example.com/?a="b"`)},
			html: `&lt;b&gt; <a href="https://example.com/?a=&#34;b&#34;">here</a>`,
		},
		{
			name: "javascript links are dropped",
			text: "here",
			ann:  []*proto.Annotation{link(0, 4, "javascript:alert(1)")},
			html: "here",
		},
		{
			name: "out of range annotation",
			text: "ab",
			ann:  []*proto.Annotation{gchatfmt.MakeAnnotation(1, 10, proto.FormatMetadata_BOLD), gchatfmt.MakeAnnotation(7, 2, proto.FormatMetadata_BOLD)},
			html: "a<strong>b</strong>",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed := gchatfmt.Parse(context.Background(), nil, &proto.Message{TextBody: pb.String(test.text), Annotations: test.ann})
			assert.Equal(t, test.text, parsed.Body)
			assert.Equal(t, test.html, parsed.FormattedBody)
		})
	}
}

func TestMentions(t *testing.T) {
	parsed := gchatfmt.Parse(context.Background(), func(_ context.Context, userID string) id.UserID {
		return id.NewUserID("googlechat_"+userID, "example.com")
	}, &proto.Message{
		TextBody: pb.String("@Alice @all"),
		Annotations: []*proto.Annotation{
			mention(0, 6, proto.UserMentionMetadata_MENTION, "123"),
			mention(7, 4, proto.UserMentionMetadata_MENTION_ALL, ""),
		},
	})
	assert.Equal(t, `<a href="https://matrix.to/#/@googlechat_123:example.com">@Alice</a> @room`, parsed.FormattedBody)
	assert.Equal(t, []id.UserID{"@googlechat_123:example.com"}, parsed.Mentions.UserIDs)
	assert.True(t, parsed.Mentions.Room)
}
