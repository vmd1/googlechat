package matrixfmt

import (
	"context"
	"html"
	"strings"

	"maunium.net/go/mautrix/event"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

func Parse(ctx context.Context, parser *HTMLParser, content *event.MessageEventContent) (string, []*proto.Annotation) {
	if content.Format != event.FormatHTML {
		if content.Mentions == nil || !content.Mentions.Room || !strings.Contains(content.Body, "@room") {
			return content.Body, nil
		}
		content = &event.MessageEventContent{
			Format:        event.FormatHTML,
			FormattedBody: strings.ReplaceAll(html.EscapeString(content.Body), "\n", "<br>"),
			Mentions:      content.Mentions,
		}
	}
	parseCtx := NewContext(ctx)
	parseCtx.AllowedMentions = content.Mentions
	parsed := parser.Parse(content.FormattedBody, parseCtx)
	if parsed == nil {
		return "", nil
	}
	var bodyRanges []*proto.Annotation
	if len(parsed.Entities) > 0 {
		bodyRanges = make([]*proto.Annotation, len(parsed.Entities))
		for i, ent := range parsed.Entities {
			bodyRanges[i] = ent.Proto()
		}
	}
	return parsed.String.String(), bodyRanges
}
