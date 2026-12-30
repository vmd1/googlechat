package gchatmeow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	requestTimeout = 30 * time.Second
	requestRetries = 3
	maxBodySize    = 32 * 1024 * 1024

	// DefaultUserAgent is used for both the login web view and API requests,
	// so that Google sees the same browser throughout. A desktop browser is
	// required, mobile ones are redirected to the app store.
	DefaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:140.0) Gecko/20100101 Firefox/140.0"
)

// ErrNotLoggedIn means Google didn't accept the cookies.
var ErrNotLoggedIn = errors.New("not logged in to Google Chat")

// ErrFileTooLarge means a download exceeded the size limit.
var ErrFileTooLarge = errors.New("file is too large")

// StatusError is an unexpected HTTP status from Google.
type StatusError struct {
	Status int
	Reason string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("unexpected HTTP status %d %s", e.Status, e.Reason)
}

func (e *StatusError) Is(target error) bool {
	return target == ErrNotLoggedIn && e.Status == http.StatusUnauthorized
}

var chatURL = &url.URL{Scheme: "https", Host: "chat.google.com", Path: "/"}

// session makes requests with the user's cookies, which are only ever sent to
// Google hosts.
type session struct {
	client    *http.Client
	external  *http.Client
	jar       *cookiejar.Jar
	userAgent string
}

func newSession(cookies Cookies, userAgent string) *session {
	jar, _ := cookiejar.New(nil) // never fails without options
	var initial []*http.Cookie
	for _, name := range CookieNames {
		value := cookies.Get(name)
		if value == "" {
			continue
		}
		cookie := &http.Cookie{Name: name, Value: value, Path: "/", Secure: true}
		if domain := CookieDomain(name); domain != chatURL.Host {
			cookie.Domain = strings.TrimPrefix(domain, ".")
		}
		initial = append(initial, cookie)
	}
	jar.SetCookies(chatURL, initial)
	if userAgent == "" {
		userAgent = DefaultUserAgent
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 90 * time.Second
	// Links in messages are chosen by other people, so don't let them reach
	// anything on the bridge's own network.
	external := http.DefaultTransport.(*http.Transport).Clone()
	external.Proxy = nil
	external.DialContext = (&net.Dialer{Timeout: 30 * time.Second, Control: publicAddressesOnly}).DialContext
	return &session{
		client: &http.Client{Jar: jar, Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			} else if req.URL.Scheme != "https" {
				return errors.New("refusing to follow insecure redirect")
			}
			return nil
		}},
		external:  &http.Client{Transport: external},
		jar:       jar,
		userAgent: userAgent,
	}
}

var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

func publicAddressesOnly(_, address string, _ syscall.RawConn) error {
	addr, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := addr.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || sharedAddressSpace.Contains(ip) {
		return fmt.Errorf("refusing to connect to non-public address %s", ip)
	}
	return nil
}

// Cookies returns the current values, which Google may have rotated.
func (s *session) Cookies() (cookies Cookies) {
	for _, cookie := range s.jar.Cookies(chatURL) {
		if cookies.Get(cookie.Name) == "" {
			cookies.Set(cookie.Name, cookie.Value)
		}
	}
	return
}

func isGoogleURL(u *url.URL) bool {
	return u.Scheme == "https" && (u.Hostname() == "google.com" || strings.HasSuffix(u.Hostname(), ".google.com"))
}

// do sends a single authenticated request. The caller must close the body.
func (s *session) do(ctx context.Context, client *http.Client, method, rawURL string, params url.Values, headers http.Header, body []byte) (*http.Response, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if !isGoogleURL(parsed) {
		return nil, fmt.Errorf("refusing to send credentials to non-Google URL with host %q", parsed.Host)
	}
	if len(params) > 0 {
		query := parsed.Query()
		for key, values := range params {
			query[key] = values
		}
		parsed.RawQuery = query.Encode()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, parsed.String(), reader)
	if err != nil {
		return nil, err
	}
	for key, values := range headers {
		req.Header[http.CanonicalHeaderKey(key)] = values
	}
	req.Header.Set("User-Agent", s.userAgent)
	return client.Do(req)
}

type response struct {
	Header http.Header
	URL    *url.URL
	Body   []byte
}

// fetch sends a request and reads the response, retrying network errors.
func (s *session) fetch(ctx context.Context, timeout time.Duration, method, rawURL string, params url.Values, headers http.Header, body []byte) (*response, error) {
	var lastErr error
	for attempt := 0; attempt < requestRetries; attempt++ {
		res, err := func() (*response, error) {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			resp, err := s.do(ctx, s.client, method, rawURL, params, headers, body)
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return nil, &StatusError{Status: resp.StatusCode, Reason: http.StatusText(resp.StatusCode)}
			}
			data, err := readLimited(resp.Body, maxBodySize)
			if err != nil {
				return nil, err
			}
			return &response{Header: resp.Header, URL: resp.Request.URL, Body: data}, nil
		}()
		var statusErr *StatusError
		if err == nil {
			return res, nil
		} else if errors.As(err, &statusErr) || ctx.Err() != nil {
			return nil, err
		}
		lastErr = err
	}
	return nil, fmt.Errorf("request failed after %d attempts: %w", requestRetries, lastErr)
}

func readLimited(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	} else if int64(len(data)) > limit {
		return nil, ErrFileTooLarge
	}
	return data, nil
}
