package connector

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/status"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow"
	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
	"go.mau.fi/mautrix-googlechat/pkg/msgconv"
	"go.mau.fi/mautrix-googlechat/pkg/msgconv/matrixfmt"
)

const (
	stateBadCredentials status.BridgeStateErrorCode = "gc-bad-credentials"
	stateDisconnected   status.BridgeStateErrorCode = "gc-disconnected"

	channelLifetime = 90 * time.Minute
	periodicSync    = time.Hour
	minBackoff      = 4 * time.Second
	maxBackoff      = 60 * time.Second
)

// Client is the connection of one login.
type Client struct {
	main    *Connector
	login   *bridgev2.UserLogin
	api     *gchatmeow.Client
	msgConv *msgconv.MessageConverter
	parser  *matrixfmt.HTMLParser

	loggedIn atomic.Bool

	lock   sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}

	// sentEdits holds the text of edits made from Matrix, by message ID, as
	// their echo can arrive before the edit request has returned.
	sentEdits sync.Map

	usersLock sync.Mutex
	users     map[string]*proto.User
}

var (
	_ bridgev2.NetworkAPI                    = (*Client)(nil)
	_ bridgev2.EditHandlingNetworkAPI        = (*Client)(nil)
	_ bridgev2.ReactionHandlingNetworkAPI    = (*Client)(nil)
	_ bridgev2.RedactionHandlingNetworkAPI   = (*Client)(nil)
	_ bridgev2.ReadReceiptHandlingNetworkAPI = (*Client)(nil)
	_ bridgev2.TypingHandlingNetworkAPI      = (*Client)(nil)
	_ bridgev2.BackfillingNetworkAPI         = (*Client)(nil)
	_ bridgev2.IdentifierResolvingNetworkAPI = (*Client)(nil)
)

func (c *Connector) LoadUserLogin(_ context.Context, login *bridgev2.UserLogin) error {
	meta := login.Metadata.(*UserLoginMetadata)
	client := &Client{
		main:  c,
		login: login,
		users: make(map[string]*proto.User),
	}
	// Without cookies every request just fails as not logged in.
	client.api = c.newAPIClient(meta.Cookies, meta.UserAgent)
	client.loggedIn.Store(len(meta.Cookies.Missing()) == 0)
	client.msgConv = &msgconv.MessageConverter{
		Client:         client.api,
		MaxFileSize:    c.maxFileSize,
		ResolveMention: client.resolveGoogleMention,
	}
	client.parser = &matrixfmt.HTMLParser{GetUIDFromMXID: client.resolveMatrixMention}
	login.Client = client
	return nil
}

func (c *Client) IsLoggedIn() bool {
	return c.loggedIn.Load()
}

func (c *Client) Connect(ctx context.Context) {
	if len(c.login.Metadata.(*UserLoginMetadata).Cookies.Missing()) > 0 {
		c.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateBadCredentials, Error: stateBadCredentials})
		return
	}
	c.Disconnect()
	c.lock.Lock()
	defer c.lock.Unlock()
	runCtx, cancel := context.WithCancel(c.login.Log.WithContext(c.main.Bridge.BackgroundCtx))
	done := make(chan struct{})
	c.cancel, c.done = cancel, done
	c.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnecting})
	go func() {
		defer close(done)
		c.run(runCtx)
	}()
}

func (c *Client) Disconnect() {
	c.lock.Lock()
	cancel, done := c.cancel, c.done
	c.cancel, c.done = nil, nil
	c.lock.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		c.login.Log.Warn().Msg("Timed out waiting for connection to close")
	}
}

func (c *Client) LogoutRemote(ctx context.Context) {
	// There's no API to end the browser session, so just forget the cookies.
	c.Disconnect()
	c.loggedIn.Store(false)
	meta := c.login.Metadata.(*UserLoginMetadata)
	meta.Cookies = gchatmeow.Cookies{}
	if err := c.login.Save(ctx); err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to forget cookies")
	}
}

func (c *Client) badCredentials(err error) {
	c.loggedIn.Store(false)
	c.login.BridgeState.Send(status.BridgeState{
		StateEvent: status.StateBadCredentials,
		Error:      stateBadCredentials,
		Message:    err.Error(),
	})
}

// saveCookies persists cookies which Google has rotated.
func (c *Client) saveCookies(ctx context.Context) {
	meta := c.login.Metadata.(*UserLoginMetadata)
	current := c.api.Cookies()
	if current == meta.Cookies || len(current.Missing()) > 0 {
		return
	}
	meta.Cookies = current
	if err := c.login.Save(ctx); err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to save updated cookies")
	}
}

// job is something to be done on the event loop, which keeps the handling of
// live events and syncs in order.
type job struct {
	event *proto.Event
	sync  bool
}

func (c *Client) run(ctx context.Context) {
	log := zerolog.Ctx(ctx)
	jobs := make(chan job, 4096)
	enqueue := func(ctx context.Context, j job) {
		select {
		case jobs <- j:
		case <-ctx.Done():
		}
	}
	var wg sync.WaitGroup
	var reconnect atomic.Pointer[context.CancelFunc]
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(periodicSync)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case j := <-jobs:
				if j.sync {
					c.sync(ctx)
				} else {
					c.handleEvent(ctx, j.event)
				}
			case <-ticker.C:
				// If messages were missed, the channel has stopped working.
				if c.sync(ctx) {
					if cancel := reconnect.Load(); cancel != nil {
						(*cancel)()
					}
				}
			}
		}
	}()
	defer wg.Wait()

	backoff := minBackoff
	for ctx.Err() == nil {
		attemptStart := time.Now()
		err := c.api.RefreshTokens(ctx)
		if err == nil {
			c.saveCookies(ctx)
			listenCtx, cancel := context.WithCancel(ctx)
			reconnect.Store(&cancel)
			connected := func(ctx context.Context) {
				c.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
				enqueue(ctx, job{sync: true})
			}
			err = c.api.Listen(listenCtx, channelLifetime, gchatmeow.Handlers{
				Connect:   connected,
				Reconnect: connected,
				Disconnect: func(_ context.Context, err error) {
					c.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateTransientDisconnect, Error: stateDisconnected})
				},
				Event: func(ctx context.Context, evt *proto.Event) {
					enqueue(ctx, job{event: evt})
				},
			})
			cancel()
		}
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, gchatmeow.ErrNotLoggedIn):
			c.badCredentials(err)
			return
		case errors.Is(err, gchatmeow.ErrChannelLifetime), errors.Is(err, context.Canceled):
			backoff = minBackoff
			continue
		}
		if time.Since(attemptStart) > 2*maxBackoff {
			backoff = minBackoff
		}
		log.Err(err).Dur("backoff", backoff).Msg("Google Chat connection failed, reconnecting")
		// A stale session ID is routine, only report it if it keeps happening.
		if !errors.Is(err, gchatmeow.ErrSIDInvalid) || backoff > minBackoff {
			state := status.StateTransientDisconnect
			if backoff >= maxBackoff {
				state = status.StateUnknownError
			}
			c.login.BridgeState.Send(status.BridgeState{StateEvent: state, Error: stateDisconnected, Message: err.Error()})
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*3/2, maxBackoff)
	}
}
