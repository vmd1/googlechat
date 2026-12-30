package gchatmeow_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	pb "google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-googlechat/internal/fakegoogle"
	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow"
	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

func newClient(t *testing.T, cookies gchatmeow.Cookies) (*gchatmeow.Client, *fakegoogle.Server) {
	server := fakegoogle.New()
	transport, stop := server.Transport()
	t.Cleanup(stop)
	client := gchatmeow.NewClient(cookies, "")
	client.SetTransport(transport)
	return client, server
}

func dm() *proto.GroupId {
	return &proto.GroupId{Id: &proto.GroupId_DmId{DmId: &proto.DmId{DmId: pb.String(fakegoogle.DMID)}}}
}

func TestBadCookies(t *testing.T) {
	cookies := fakegoogle.Cookies
	cookies.SID = "expired"
	client, _ := newClient(t, cookies)
	assert.ErrorIs(t, client.RefreshTokens(context.Background()), gchatmeow.ErrNotLoggedIn)
	_, err := client.GetSelfUserStatus(context.Background())
	assert.ErrorIs(t, err, gchatmeow.ErrNotLoggedIn)
}

func TestRequests(t *testing.T) {
	ctx := context.Background()
	client, server := newClient(t, fakegoogle.Cookies)
	require.NoError(t, client.RefreshTokens(ctx))

	self, err := client.GetSelfUserStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, fakegoogle.SelfID, self.GetUserStatus().GetUserId().GetId())

	users, err := client.GetMembers(ctx, fakegoogle.OtherID)
	require.NoError(t, err)
	require.Len(t, users, 1)
	assert.Equal(t, "Fake Friend", users[0].GetName())

	require.NoError(t, client.UpdateReaction(ctx, &proto.MessageId{MessageId: pb.String("m")}, "👍", false))
	reaction := server.Requests("update_reaction")[0].(*proto.UpdateReactionRequest)
	assert.Equal(t, proto.UpdateReactionRequest_REMOVE, reaction.GetType())
	assert.Equal(t, "👍", reaction.GetEmoji().GetUnicode())
	assert.Equal(t, proto.RequestHeader_WEB, reaction.GetRequestHeader().GetClientType())

	uploaded, err := client.UploadFile(ctx, []byte("hello"), fakegoogle.DMID, "a.txt", "text/plain")
	require.NoError(t, err)
	assert.Equal(t, "a.txt", uploaded.GetContentName())
	file, err := client.Download(ctx, "https://chat.google.com/api/get_attachment_url?attachment_token="+uploaded.GetAttachmentToken(), 100)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(file.Data))
	_, err = client.Download(ctx, "https://chat.google.com/api/get_attachment_url?attachment_token="+uploaded.GetAttachmentToken(), 4)
	assert.ErrorIs(t, err, gchatmeow.ErrFileTooLarge)
}

func TestListen(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, server := newClient(t, fakegoogle.Cookies)
	require.NoError(t, client.RefreshTokens(ctx))

	connected := make(chan struct{})
	events := make(chan *proto.Event, 10)
	done := make(chan error, 1)
	go func() {
		done <- client.Listen(ctx, time.Hour, gchatmeow.Handlers{
			Connect: func(context.Context) { close(connected) },
			Event:   func(_ context.Context, evt *proto.Event) { events <- evt },
		})
	}()
	select {
	case <-connected:
	case err := <-done:
		t.Fatal("channel closed early:", err)
	}
	// The COMPASS cookie from registering is picked up.
	assert.Equal(t, "dynamite-ui=fake", client.Cookies().COMPASS)

	for _, text := range []string{"first 🎆 message\nwith a newline", "second"} {
		server.Receive(text)
		select {
		case evt := <-events:
			msg := evt.GetBody().GetMessagePosted().GetMessage()
			assert.Equal(t, text, msg.GetTextBody())
			assert.Equal(t, fakegoogle.OtherID, msg.GetCreator().GetUserId().GetId())
			assert.Equal(t, fakegoogle.DMID, evt.GetGroupId().GetDmId().GetDmId())
			assert.NotZero(t, evt.GetGroupRevision().GetTimestamp())
		case <-ctx.Done():
			t.Fatal("no event")
		}
	}
	cancel()
	assert.True(t, errors.Is(<-done, context.Canceled))
}

func TestCredentialsOnlySentToGoogle(t *testing.T) {
	client := gchatmeow.NewClient(fakegoogle.Cookies, "")
	var sawCookies []string
	client.SetTransport(roundTrip(func(req *http.Request) (*http.Response, error) {
		if len(req.Cookies()) > 0 {
			sawCookies = append(sawCookies, req.URL.Host)
		}
		header := http.Header{}
		if req.URL.Host == "chat.google.com" {
			header.Set("Location", "https://files.example.com/x")
			return &http.Response{StatusCode: http.StatusFound, Header: header, Body: http.NoBody, Request: req}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody, Request: req}, nil
	}))
	_, err := client.Download(context.Background(), "https://chat.google.com/file", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"chat.google.com"}, sawCookies)
	_, err = client.Download(context.Background(), "http://files.example.com/x", 10)
	assert.Error(t, err)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
