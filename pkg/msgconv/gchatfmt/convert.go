// Package gchatfmt converts Google Chat annotations to Matrix HTML.
package gchatfmt

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"slices"
	"strings"
	"unicode/utf16"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

// MentionResolver returns the Matrix user for a Google user ID, or an empty
// string if there isn't one.
type MentionResolver func(ctx context.Context, userID string) id.UserID

type span struct {
	start, end int
	annotation *proto.Annotation
}

type renderer struct {
	ctx      context.Context
	text     []uint16
	resolve  MentionResolver
	mentions *event.Mentions
}

// Parse converts the text of a message.
func Parse(ctx context.Context, resolve MentionResolver, msg *proto.Message) *event.MessageEventContent {
	content := &event.MessageEventContent{
		MsgType:  event.MsgText,
		Body:     msg.GetTextBody(),
		Mentions: &event.Mentions{},
	}
	r := &renderer{ctx: ctx, text: utf16.Encode([]rune(msg.GetTextBody())), resolve: resolve, mentions: content.Mentions}
	var spans []span
	for _, annotation := range msg.GetAnnotations() {
		// Other annotations are chips rendered separately from the text.
		if annotation.GetChipRenderType() != proto.Annotation_DO_NOT_RENDER {
			continue
		} else if annotation.GetFormatMetadata() == nil && annotation.GetUrlMetadata() == nil && annotation.GetUserMentionMetadata() == nil {
			continue
		}
		start := max(int(annotation.GetStartIndex()), 0)
		end := min(start+int(annotation.GetLength()), len(r.text))
		if end > start {
			spans = append(spans, span{start, end, annotation})
		}
	}
	if len(spans) == 0 {
		return content
	}
	content.Format = event.FormatHTML
	content.FormattedBody = r.render(0, len(r.text), spans, false)
	return content
}

func (r *renderer) escape(start, end int, pre bool) string {
	escaped := html.EscapeString(string(utf16.Decode(r.text[start:end])))
	if !pre {
		escaped = strings.ReplaceAll(escaped, "\n", "<br/>")
	}
	return escaped
}

func isList(s span) bool {
	return s.annotation.GetFormatMetadata().GetFormatType() == proto.FormatMetadata_BULLETED_LIST
}

// compareSpans sorts by start, then the longest first, with lists outside
// everything else covering the same text.
func compareSpans(a, b span) int {
	switch {
	case a.start != b.start:
		return a.start - b.start
	case a.end != b.end:
		return b.end - a.end
	case isList(a) != isList(b):
		if isList(a) {
			return -1
		}
		return 1
	}
	return 0
}

// render renders text[start:end]. Spans must be within that range. Overlapping
// ones are split so that the tags nest.
func (r *renderer) render(start, end int, spans []span, pre bool) string {
	slices.SortStableFunc(spans, compareSpans)
	var out strings.Builder
	pos := start
	for len(spans) > 0 {
		current := spans[0]
		var children, later []span
		for _, s := range spans[1:] {
			if s.start >= current.end {
				later = append(later, s)
				continue
			}
			children = append(children, span{s.start, min(s.end, current.end), s.annotation})
			if s.end > current.end {
				later = append(later, span{current.end, s.end, s.annotation})
			}
		}
		spans = later
		slices.SortStableFunc(spans, compareSpans)
		out.WriteString(r.escape(pos, current.start, pre))
		out.WriteString(r.wrap(current, children, pre))
		pos = current.end
	}
	out.WriteString(r.escape(pos, end, pre))
	return out.String()
}

func (r *renderer) wrap(s span, children []span, pre bool) string {
	format := s.annotation.GetFormatMetadata()
	if format.GetFormatType() == proto.FormatMetadata_HIDDEN {
		return ""
	}
	isPre := format.GetFormatType() == proto.FormatMetadata_MONOSPACE_BLOCK
	inner := r.render(s.start, s.end, children, pre || isPre)
	tag := func(name string) string { return "<" + name + ">" + inner + "</" + name + ">" }
	if format != nil {
		switch format.GetFormatType() {
		case proto.FormatMetadata_BOLD:
			return tag("strong")
		case proto.FormatMetadata_ITALIC:
			return tag("em")
		case proto.FormatMetadata_UNDERLINE:
			return tag("u")
		case proto.FormatMetadata_STRIKE:
			return tag("del")
		case proto.FormatMetadata_MONOSPACE, proto.FormatMetadata_SOURCE_CODE:
			return tag("code")
		case proto.FormatMetadata_MONOSPACE_BLOCK:
			return "<pre><code>" + inner + "</code></pre>"
		case proto.FormatMetadata_FONT_COLOR:
			color := uint32(int64(format.GetFontColor())+(1<<31)) & 0xFFFFFF
			return fmt.Sprintf(`<font color="#%06x">%s</font>`, color, inner)
		case proto.FormatMetadata_BULLETED_LIST:
			return tag("ul")
		case proto.FormatMetadata_BULLETED_LIST_ITEM:
			return tag("li")
		}
		return inner
	} else if meta := s.annotation.GetUrlMetadata(); meta != nil {
		target, err := url.Parse(meta.GetUrl().GetUrl())
		if err != nil || !slices.Contains([]string{"http", "https", "mailto"}, target.Scheme) {
			return inner
		}
		return fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(target.String()), inner)
	} else if meta := s.annotation.GetUserMentionMetadata(); meta != nil {
		if meta.GetType() == proto.UserMentionMetadata_MENTION_ALL {
			r.mentions.Room = true
			return "@room"
		}
		if r.resolve == nil {
			return inner
		}
		mxid := r.resolve(r.ctx, meta.GetId().GetId())
		if mxid == "" {
			return inner
		}
		r.mentions.Add(mxid)
		return fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(mxid.URI().MatrixToURL()), inner)
	}
	return inner
}
