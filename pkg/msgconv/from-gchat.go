package msgconv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"mime"
	"net/url"
	"strings"
	"unicode/utf16"

	"github.com/rs/zerolog"
	pb "google.golang.org/protobuf/proto"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow"
	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
	"go.mau.fi/mautrix-googlechat/pkg/msgconv/gchatfmt"
)

const attachmentURL = "https://chat.google.com/api/get_attachment_url"

// Attachment is a file referred to by a message.
type Attachment struct {
	URL      string
	Name     string
	MimeType string
}

// Parsed is the content of a message, before any files are downloaded.
type Parsed struct {
	Message     *proto.Message
	Attachments []Attachment
	// Previews are links in the text which have a title or a picture.
	Previews []*proto.Annotation
}

func annotationText(text []uint16, annotation *proto.Annotation) string {
	start := min(max(int(annotation.GetStartIndex()), 0), len(text))
	end := min(start+max(int(annotation.GetLength()), 0), len(text))
	return string(utf16.Decode(text[start:end]))
}

// Preprocess splits a message into its text and files.
func Preprocess(msg *proto.Message) *Parsed {
	parsed := &Parsed{Message: pb.Clone(msg).(*proto.Message)}
	text := utf16.Encode([]rune(msg.GetTextBody()))
	addLink := func(id, link string) {
		body := parsed.Message.GetTextBody()
		if strings.Contains(body, id) {
			return
		} else if body != "" {
			link = body + "\n\n" + link
		}
		parsed.Message.TextBody = &link
	}
	for _, annotation := range msg.GetAnnotations() {
		switch meta := annotation.GetMetadata().(type) {
		case *proto.Annotation_UploadMetadata:
			upload := meta.UploadMetadata
			query := url.Values{
				"url_type":         {"DOWNLOAD_URL"},
				"attachment_token": {upload.GetAttachmentToken()},
			}
			if strings.HasPrefix(upload.GetContentType(), "image/") {
				query.Set("url_type", "FIFE_URL")
				query.Set("sz", "w10000-h10000")
				query.Set("content_type", upload.GetContentType())
			}
			parsed.Attachments = append(parsed.Attachments, Attachment{
				URL:      attachmentURL + "?" + query.Encode(),
				Name:     upload.GetContentName(),
				MimeType: upload.GetContentType(),
			})
		case *proto.Annotation_UrlMetadata:
			link := meta.UrlMetadata
			if link.GetShouldNotRender() {
				continue
			}
			source := link.GetImageUrl()
			if source == "" {
				source = link.GetUrl().GetUrl()
			}
			isMedia := strings.HasPrefix(link.GetMimeType(), "image/") || strings.HasPrefix(link.GetMimeType(), "video/")
			if annotation.GetLength() > 0 && !isMedia {
				if link.GetTitle() != "" {
					parsed.Previews = append(parsed.Previews, annotation)
				}
			} else if source != "" {
				parsed.Attachments = append(parsed.Attachments, Attachment{URL: source, MimeType: link.GetMimeType()})
			}
		case *proto.Annotation_VideoCallMetadata:
			if link := meta.VideoCallMetadata.GetMeetingSpace().GetMeetingUrl(); link != "" {
				addLink(link, link)
			}
		case *proto.Annotation_DriveMetadata:
			if id := meta.DriveMetadata.GetId(); id != "" && !strings.Contains(string(utf16.Decode(text)), id) {
				addLink(id, "https://drive.google.com/open?"+url.Values{"id": {id}}.Encode())
			}
		case *proto.Annotation_YoutubeMetadata:
			if id := meta.YoutubeMetadata.GetId(); id != "" {
				addLink(id, "https://www.youtube.com/watch?"+url.Values{"v": {id}}.Encode())
			}
		}
	}
	return parsed
}

// ToMatrix converts a Google Chat message.
func (mc *MessageConverter) ToMatrix(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *proto.Message) (*bridgev2.ConvertedMessage, error) {
	parsed := Preprocess(msg)
	cm := &bridgev2.ConvertedMessage{}
	if parsed.Message.GetTextBody() != "" {
		content := gchatfmt.Parse(ctx, mc.ResolveMention, parsed.Message)
		content.BeeperLinkPreviews = mc.previews(ctx, portal, intent, parsed)
		cm.Parts = append(cm.Parts, &bridgev2.ConvertedMessagePart{Type: event.EventMessage, Content: content})
	}
	for i, attachment := range parsed.Attachments {
		content, err := mc.attachment(ctx, portal, intent, attachment)
		if errors.Is(err, errIgnored) {
			continue
		} else if err != nil {
			zerolog.Ctx(ctx).Err(err).Msg("Failed to bridge attachment")
			reason := "see Google Chat"
			if errors.Is(err, gchatmeow.ErrFileTooLarge) {
				reason = "it is too large"
			}
			content = &event.MessageEventContent{MsgType: event.MsgNotice, Body: fmt.Sprintf("Failed to bridge an attachment: %s", reason)}
		}
		cm.Parts = append(cm.Parts, &bridgev2.ConvertedMessagePart{
			ID:      networkid.PartID(fmt.Sprintf("att%d", i)),
			Type:    event.EventMessage,
			Content: content,
		})
	}
	if len(cm.Parts) == 0 {
		return nil, fmt.Errorf("%w: unsupported message type", bridgev2.ErrIgnoringRemoteEvent)
	}
	topic := msg.GetId().GetParentId().GetTopicId().GetTopicId()
	if topic != "" && topic != msg.GetId().GetMessageId() {
		root := networkid.MessageID(topic)
		cm.ThreadRoot = &root
	}
	if reply := msg.GetReplyTo().GetId().GetMessageId(); reply != "" {
		cm.ReplyTo = &networkid.MessageOptionalPartID{MessageID: networkid.MessageID(reply)}
	}
	cm.MergeCaption()
	return cm, nil
}

var errIgnored = errors.New("not a file")

func (mc *MessageConverter) attachment(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, att Attachment) (*event.MessageEventContent, error) {
	file, err := mc.Client.Download(ctx, att.URL, mc.MaxFileSize)
	if err != nil {
		return nil, err
	}
	mimeType := file.MimeType
	if att.MimeType != "" && (mimeType == "application/octet-stream" || mimeType == "") {
		mimeType = att.MimeType
	}
	// Links to web pages aren't attachments.
	if mimeType == "text/html" && att.Name == "" {
		return nil, errIgnored
	}
	msgType := event.MsgFile
	switch kind, _, _ := strings.Cut(mimeType, "/"); kind {
	case "image":
		msgType = event.MsgImage
	case "video":
		msgType = event.MsgVideo
	case "audio":
		msgType = event.MsgAudio
	}
	name := att.Name
	if name == "" {
		name = file.FileName
	}
	if name == "" {
		name = strings.TrimPrefix(string(msgType), "m.")
		if extensions, _ := mime.ExtensionsByType(mimeType); len(extensions) > 0 {
			name += extensions[0]
		}
	}
	content := &event.MessageEventContent{
		MsgType:  msgType,
		Body:     name,
		Info:     &event.FileInfo{MimeType: mimeType, Size: len(file.Data)},
		Mentions: &event.Mentions{},
	}
	if msgType == event.MsgImage {
		if config, _, err := image.DecodeConfig(bytes.NewReader(file.Data)); err == nil {
			content.Info.Width, content.Info.Height = config.Width, config.Height
		}
	}
	content.URL, content.File, err = intent.UploadMedia(ctx, portal.MXID, file.Data, name, mimeType)
	if err != nil {
		return nil, fmt.Errorf("failed to upload to Matrix: %w", err)
	}
	return content, nil
}

func (mc *MessageConverter) previews(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, parsed *Parsed) (previews []*event.BeeperLinkPreview) {
	text := utf16.Encode([]rune(parsed.Message.GetTextBody()))
	for _, annotation := range parsed.Previews {
		meta := annotation.GetUrlMetadata()
		preview := &event.BeeperLinkPreview{
			MatchedURL: annotationText(text, annotation),
			LinkPreview: event.LinkPreview{
				CanonicalURL: meta.GetUrl().GetUrl(),
				Title:        meta.GetTitle(),
				Description:  meta.GetSnippet(),
			},
		}
		if meta.GetImageUrl() != "" {
			image, err := mc.attachment(ctx, portal, intent, Attachment{URL: meta.GetImageUrl()})
			if err != nil {
				zerolog.Ctx(ctx).Debug().Err(err).Msg("Failed to bridge link preview image")
			} else if image.MsgType == event.MsgImage {
				preview.ImageURL = image.URL
				preview.ImageEncryption = image.File
				preview.ImageType = image.Info.MimeType
				preview.ImageSize = event.IntOrString(image.Info.Size)
				preview.ImageWidth = event.IntOrString(image.Info.Width)
				preview.ImageHeight = event.IntOrString(image.Info.Height)
			}
		}
		previews = append(previews, preview)
	}
	return
}
