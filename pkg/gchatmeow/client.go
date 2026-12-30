package gchatmeow

import (
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	pb "google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

const (
	baseURL = "https://chat.google.com/u/0"
	// The xsrf token is refreshed when older than this.
	tokenLifetime = 12 * time.Hour
)

var wizPattern = regexp.MustCompile(`>window\.WIZ_global_data = (\{.+?\});</script>`)

// Client is a Google Chat web client.
type Client struct {
	// MaxRetries and RetryBackoff configure long polling retries.
	MaxRetries   int
	RetryBackoff time.Duration

	session *session

	mu           sync.Mutex
	xsrfToken    string
	tokenFetched time.Time
	requestID    int64
}

// NewClient creates a client for the given cookies. An empty user agent means
// DefaultUserAgent.
func NewClient(cookies Cookies, userAgent string) *Client {
	return &Client{
		MaxRetries:   3,
		RetryBackoff: 2 * time.Second,
		session:      newSession(cookies, userAgent),
	}
}

// SetTransport replaces the HTTP transport, for tests.
func (c *Client) SetTransport(transport http.RoundTripper) {
	c.session.client.Transport = transport
	c.session.external.Transport = transport
}

// Cookies returns the current cookie values.
func (c *Client) Cookies() Cookies {
	return c.session.Cookies()
}

// RefreshTokens checks that the cookies work and fetches a new xsrf token.
func (c *Client) RefreshTokens(ctx context.Context) error {
	res, err := c.session.fetch(ctx, requestTimeout, http.MethodGet, baseURL+"/mole/world", url.Values{
		"origin": {"https://mail.google.com"},
		"shell":  {"9"},
		"hl":     {"en"},
		"wfi":    {"gtn-roster-iframe-id"},
		"hs":     {`["h_hs",null,null,[1,0],null,null,"gmail.pinto-server_20230730.06_p0",1,null,[15,38,36,35,26,30,41,18,24,11,21,14,6],null,null,"3Mu86PSulM4.en..es5",0,null,null,[0]]`},
	}, http.Header{"Referer": {"https://mail.google.com/"}}, nil)
	if err != nil {
		return fmt.Errorf("failed to fetch tokens: %w", err)
	}
	switch res.URL.Hostname() {
	case "accounts.google.com", "workspace.google.com":
		return ErrNotLoggedIn
	}
	match := wizPattern.FindSubmatch(res.Body)
	if match == nil {
		return fmt.Errorf("didn't find WIZ_global_data in /mole/world response")
	}
	var data struct {
		App  string `json:"qwAQke"`
		XSRF string `json:"SMqcke"`
	}
	if err = json.Unmarshal(match[1], &data); err != nil {
		return fmt.Errorf("invalid WIZ_global_data in /mole/world response: %w", err)
	}
	if data.App == "AccountsSignInUi" || data.XSRF == "" {
		return ErrNotLoggedIn
	}
	c.mu.Lock()
	c.xsrfToken, c.tokenFetched = data.XSRF, time.Now()
	c.mu.Unlock()
	return nil
}

func (c *Client) requestHeader() *proto.RequestHeader {
	return &proto.RequestHeader{
		ClientType:    proto.RequestHeader_WEB.Enum(),
		ClientVersion: pb.Int64(2440378181258),
		ClientFeatureCapabilities: &proto.ClientFeatureCapabilities{
			SpamRoomInvitesLevel: proto.ClientFeatureCapabilities_FULLY_SUPPORTED.Enum(),
		},
	}
}

// SplitEventBodies turns an event with several bodies into several events.
func SplitEventBodies(evt *proto.Event) (events []*proto.Event) {
	if evt == nil {
		return nil
	}
	bodies := evt.Bodies
	base := pb.Clone(evt).(*proto.Event)
	base.Bodies = nil
	if base.Body != nil {
		events = append(events, base)
	}
	for _, body := range bodies {
		clone := pb.Clone(base).(*proto.Event)
		clone.Body = pb.Clone(body).(*proto.Event_EventBody)
		clone.Type = body.EventType
		events = append(events, clone)
	}
	return
}

// Download is a downloaded file.
type Download struct {
	Data     []byte
	MimeType string
	FileName string
}

// Download fetches an attachment or image. Cookies are only sent to Google
// hosts, and other hosts must have public addresses.
func (c *Client) Download(ctx context.Context, rawURL string, maxSize int64) (*Download, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	current, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if current.Scheme == "" {
		current.Scheme = "https"
	}
	// Redirects are followed manually to add cookies back when redirected from
	// googleusercontent.com to chat.google.com.
	for range 10 {
		var resp *http.Response
		if isGoogleURL(current) {
			noRedirect := *c.session.client
			noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			resp, err = c.session.do(ctx, &noRedirect, http.MethodGet, current.String(), nil, nil, nil)
		} else if current.Scheme != "https" {
			return nil, fmt.Errorf("refusing to download over %q", current.Scheme)
		} else {
			noRedirect := *c.session.external
			noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			var req *http.Request
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, current.String(), nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("User-Agent", c.session.userAgent)
			resp, err = noRedirect.Do(req)
		}
		if err != nil {
			return nil, err
		}
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			location, err := resp.Location()
			_ = resp.Body.Close()
			if err != nil {
				return nil, err
			}
			current = location
		case http.StatusOK:
			return readDownload(resp, current, maxSize)
		default:
			_ = resp.Body.Close()
			return nil, &StatusError{Status: resp.StatusCode, Reason: http.StatusText(resp.StatusCode)}
		}
	}
	return nil, fmt.Errorf("too many redirects")
}

func readDownload(resp *http.Response, source *url.URL, maxSize int64) (*Download, error) {
	defer resp.Body.Close()
	if resp.ContentLength > maxSize {
		return nil, ErrFileTooLarge
	}
	data, err := readLimited(resp.Body, maxSize)
	if err != nil {
		return nil, err
	}
	dl := &Download{Data: data, MimeType: resp.Header.Get("Content-Type")}
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		dl.FileName = params["filename"]
	}
	if dl.FileName == "" {
		if base := path.Base(source.Path); base != "/" && base != "." && base != "get_attachment_url" {
			dl.FileName = base
		}
	}
	if dl.MimeType == "" {
		dl.MimeType = http.DetectContentType(data)
	}
	dl.MimeType, _, _ = strings.Cut(dl.MimeType, ";")
	return dl, nil
}
