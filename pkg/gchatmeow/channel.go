package gchatmeow

// The "webchannel" (BrowserChannel) protocol simulates a socket with
// long-polling requests. See maugclib/channel.py in the Python bridge.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

const (
	channelURL = "https://chat.google.com/u/0/webchannel/"
	// Long-polling requests get heartbeats every 15-30 seconds.
	pushTimeout  = 60 * time.Second
	maxChunkSize = 16 * 1024 * 1024
)

var (
	// ErrSIDInvalid means events may have been missed and a sync is needed.
	ErrSIDInvalid = errors.New("channel session ID became invalid")
	// ErrChannelLifetime means the channel was closed because it got old.
	ErrChannelLifetime = errors.New("channel lifetime expired")
	// ErrRetriesExhausted means long polling kept failing.
	ErrRetriesExhausted = errors.New("ran out of retries for long polling")

	errSIDExpiring = errors.New("channel session ID is about to expire")
)

// Handlers receives events from Listen. The functions are called sequentially,
// so that events stay in order.
type Handlers struct {
	// Connect is called when the first data arrives.
	Connect func(ctx context.Context)
	// Reconnect is called when data arrives again after Disconnect.
	Reconnect  func(ctx context.Context)
	Disconnect func(ctx context.Context, err error)
	Event      func(ctx context.Context, evt *proto.Event)
}

type channel struct {
	client   *Client
	handlers Handlers
	parser   chunkParser

	connected     bool
	everConnected bool

	sid string
	aid int64
	ofs int
	rid int
}

// chunkParser splits the response stream into chunks, which are prefixed with
// their length in UTF-16 code units and a newline.
type chunkParser struct {
	buf []byte
}

func (p *chunkParser) push(data []byte) (chunks []string, err error) {
	p.buf = append(p.buf, data...)
	for {
		newline := strings.IndexByte(string(p.buf[:min(len(p.buf), 20)]), '\n')
		if newline < 0 {
			if len(p.buf) >= 20 {
				return chunks, errors.New("invalid chunk length prefix")
			}
			return
		}
		length, err := strconv.Atoi(string(p.buf[:newline]))
		if err != nil || length < 0 || length > maxChunkSize {
			return chunks, errors.New("invalid chunk length prefix")
		}
		offset, units := newline+1, 0
		for units < length {
			if !utf8.FullRune(p.buf[offset:]) {
				return chunks, nil
			}
			r, size := utf8.DecodeRune(p.buf[offset:])
			offset += size
			units += max(utf16.RuneLen(r), 1)
		}
		chunks = append(chunks, string(p.buf[newline+1:offset]))
		p.buf = p.buf[offset:]
	}
}

func uniqueID() string {
	return strconv.FormatUint(rand.Uint64(), 36)
}

// Listen receives events until the context is cancelled or the channel fails.
func (c *Client) Listen(ctx context.Context, maxAge time.Duration, handlers Handlers) error {
	ch := &channel{client: c, handlers: handlers, rid: 10000 + rand.IntN(89999)}
	if err := ch.register(ctx); err != nil {
		return fmt.Errorf("failed to register channel: %w", err)
	}
	start := time.Now()
	retries := 0
	skipBackoff := false
	var lastErr error
	for retries <= c.MaxRetries {
		if time.Since(start) > maxAge {
			return ErrChannelLifetime
		}
		if retries > 0 && !skipBackoff {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(c.RetryBackoff << (retries - 1)):
			}
		}
		skipBackoff = false
		ch.parser = chunkParser{}
		err := ch.longPoll(ctx)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err == nil:
			retries = 0
		case errors.Is(err, errSIDExpiring):
			if err = ch.register(ctx); err != nil {
				return fmt.Errorf("failed to re-register channel: %w", err)
			}
			retries++
			skipBackoff = true
		case errors.Is(err, ErrSIDInvalid), errors.Is(err, ErrNotLoggedIn):
			return err
		default:
			lastErr = err
			retries++
			zerolog.Ctx(ctx).Warn().Err(err).Int("retry", retries).Msg("Long polling request failed")
			if ch.connected {
				ch.connected = false
				if handlers.Disconnect != nil {
					handlers.Disconnect(ctx, err)
				}
			}
		}
	}
	return fmt.Errorf("%w: %w", ErrRetriesExhausted, lastErr)
}

func (ch *channel) register(ctx context.Context) error {
	ch.sid, ch.aid, ch.ofs = "", 0, 0
	_, err := ch.client.session.fetch(ctx, requestTimeout, http.MethodGet, channelURL+"register", url.Values{
		"ignore_compass_cookie": {"1"},
	}, http.Header{"Content-Type": {"application/x-protobuf"}}, nil)
	return err
}

func (ch *channel) sendStreamEvent(ctx context.Context, request *proto.StreamEventsRequest) error {
	data, err := EncodePBLite(request)
	if err != nil {
		return err
	}
	params := url.Values{
		"VER": {"8"},
		"RID": {strconv.Itoa(ch.rid)},
		"t":   {"1"},
		"SID": {ch.sid},
		"AID": {strconv.FormatInt(ch.aid, 10)},
	}
	ch.rid++
	form := url.Values{
		"count":     {"1"},
		"ofs":       {strconv.Itoa(ch.ofs)},
		"req0_data": {string(data)},
	}
	ch.ofs++
	_, err = ch.client.session.fetch(ctx, requestTimeout, http.MethodPost, channelURL+"events", params,
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, []byte(form.Encode()))
	return err
}

// acknowledge tells the server the session ID was received and sends the
// initial ping.
func (ch *channel) acknowledge(ctx context.Context) error {
	_, err := ch.client.session.fetch(ctx, requestTimeout, http.MethodGet, channelURL+"events", url.Values{
		"VER":  {"8"},
		"RID":  {"rpc"},
		"SID":  {ch.sid},
		"AID":  {strconv.FormatInt(ch.aid, 10)},
		"CI":   {"0"},
		"TYPE": {"xmlhttp"},
		"zx":   {uniqueID()},
		"t":    {"1"},
	}, nil, nil)
	if err != nil {
		return fmt.Errorf("failed to acknowledge session ID: %w", err)
	}
	return ch.sendStreamEvent(ctx, &proto.StreamEventsRequest{
		PingEvent: &proto.PingEvent{
			State:                      proto.PingEvent_ACTIVE.Enum(),
			ApplicationFocusState:      proto.PingEvent_FOCUS_STATE_FOREGROUND.Enum(),
			ClientInteractiveState:     proto.PingEvent_INTERACTIVE.Enum(),
			ClientNotificationsEnabled: ptr(true),
		},
	})
}

func ptr[T any](val T) *T { return &val }

func parseSIDResponse(response string) (string, error) {
	// [[0,["c","SID_HERE","",8,12]]]
	var data [][]any
	if err := json.Unmarshal([]byte(response), &data); err != nil {
		return "", err
	}
	if len(data) > 0 && len(data[0]) > 1 {
		if inner, ok := data[0][1].([]any); ok && len(inner) > 1 {
			if sid, ok := inner[1].(string); ok && sid != "" {
				return sid, nil
			}
		}
	}
	return "", errors.New("unexpected session ID response format")
}

func (ch *channel) longPoll(ctx context.Context) error {
	params := url.Values{
		"VER": {"8"},
		"RID": {strconv.Itoa(ch.rid)},
		"t":   {"1"},
		"zx":  {uniqueID()},
	}
	if ch.sid == "" {
		params.Set("CVER", "22")
		params.Set("$req", "count=1&ofs=0&req0_data=%5B%5D")
		params.Set("SID", "null")
		ch.rid++
	} else {
		params.Set("CI", "0")
		params.Set("TYPE", "xmlhttp")
		params.Set("RID", "rpc")
		params.Set("AID", strconv.FormatInt(ch.aid, 10))
		params.Set("SID", ch.sid)
	}

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchdog := time.AfterFunc(pushTimeout, cancel)
	defer watchdog.Stop()

	resp, err := ch.client.session.do(reqCtx, ch.client.session.client, http.MethodGet, channelURL+"events", params, http.Header{
		"Referer": {"https://chat.google.com/"},
	}, nil)
	if err != nil {
		return fmt.Errorf("long polling request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusBadRequest && (strings.Contains(resp.Status, "Unknown SID") || strings.Contains(string(body), "Unknown SID")) {
			return ErrSIDInvalid
		}
		return &StatusError{Status: resp.StatusCode, Reason: http.StatusText(resp.StatusCode)}
	}

	if initial := resp.Header.Get("X-HTTP-Initial-Response"); initial != "" {
		sid, err := parseSIDResponse(initial)
		if err != nil {
			return err
		}
		if ch.sid != sid {
			ch.sid, ch.aid, ch.ofs = sid, 0, 0
			if err = ch.acknowledge(reqCtx); err != nil {
				return err
			}
		}
	}

	buffer := make([]byte, 64*1024)
	for {
		watchdog.Reset(pushTimeout)
		n, err := resp.Body.Read(buffer)
		// The time spent handling events shouldn't count against the server.
		watchdog.Stop()
		if n > 0 {
			if pushErr := ch.onData(ctx, buffer[:n]); pushErr != nil {
				return pushErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		} else if errors.Is(err, io.ErrUnexpectedEOF) {
			return errSIDExpiring
		} else if err != nil {
			return fmt.Errorf("failed to read push data: %w", err)
		}
	}
}

func (ch *channel) onData(ctx context.Context, data []byte) error {
	chunks, err := ch.parser.push(data)
	if err != nil {
		return err
	}
	for _, chunk := range chunks {
		if !ch.connected {
			ch.connected = true
			if !ch.everConnected {
				ch.everConnected = true
				if ch.handlers.Connect != nil {
					ch.handlers.Connect(ctx)
				}
			} else if ch.handlers.Reconnect != nil {
				ch.handlers.Reconnect(ctx)
			}
		}
		var container [][]json.RawMessage
		if err = json.Unmarshal([]byte(chunk), &container); err != nil {
			return fmt.Errorf("failed to parse chunk: %w", err)
		}
		for _, inner := range container {
			if len(inner) != 2 {
				return fmt.Errorf("unexpected array of length %d in chunk", len(inner))
			}
			var arrayID int64
			if err = json.Unmarshal(inner[0], &arrayID); err != nil {
				return fmt.Errorf("invalid array ID in chunk: %w", err)
			}
			ch.onArray(ctx, inner[1])
			ch.aid = arrayID
		}
	}
	return nil
}

func (ch *channel) onArray(ctx context.Context, data json.RawMessage) {
	var array []json.RawMessage
	if err := json.Unmarshal(data, &array); err != nil || len(array) == 0 {
		return
	}
	if string(array[0]) == `"noop"` {
		return
	}
	var resp proto.StreamEventsResponse
	if err := DecodePBLite(array[0], &resp); err != nil {
		zerolog.Ctx(ctx).Debug().Err(err).Msg("Ignoring undecodable channel array")
		return
	}
	for _, evt := range SplitEventBodies(resp.GetEvent()) {
		if ch.handlers.Event != nil {
			ch.handlers.Event(ctx, evt)
		}
	}
}
