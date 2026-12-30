package connector

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	pb "google.golang.org/protobuf/proto"
	"gopkg.in/yaml.v3"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

func TestPortalIDs(t *testing.T) {
	for _, portal := range []networkid.PortalID{"dm:abc", "space:def"} {
		group, err := groupID(portal)
		require.NoError(t, err)
		assert.Equal(t, portal, portalID(group))
	}
	for _, portal := range []networkid.PortalID{"", "dm:", "abc", "room:x"} {
		_, err := groupID(portal)
		assert.Error(t, err, portal)
	}
	assert.Empty(t, portalID(&proto.GroupId{}))
}

func TestConfig(t *testing.T) {
	var cfg Config
	require.NoError(t, yaml.Unmarshal([]byte(exampleConfig), &cfg))
	assert.Equal(t, 20, cfg.InitialChatSync)
	assert.Equal(t, "Ann Lee", cfg.FormatDisplayname(DisplaynameParams{FirstName: "Ann", LastName: "Lee"}))
	assert.Equal(t, "a@example.com", cfg.FormatDisplayname(DisplaynameParams{Email: "a@example.com"}))
}

// The shape of this step is what clients rely on to collect the cookies.
func TestLoginStep(t *testing.T) {
	conn := &Connector{}
	process, err := conn.CreateLogin(context.Background(), nil, "cookies")
	require.NoError(t, err)
	_, err = conn.CreateLogin(context.Background(), nil, "other")
	assert.ErrorIs(t, err, bridgev2.ErrInvalidLoginFlowID)
	step, err := process.Start(context.Background())
	require.NoError(t, err)
	data, err := json.Marshal(step)
	require.NoError(t, err)
	var decoded struct {
		Type    string `json:"type"`
		Cookies struct {
			URL       string `json:"url"`
			UserAgent string `json:"user_agent"`
			Fields    []struct {
				ID       string `json:"id"`
				Required bool   `json:"required"`
				Sources  []struct {
					Type         string `json:"type"`
					Name         string `json:"name"`
					CookieDomain string `json:"cookie_domain"`
				} `json:"sources"`
			} `json:"fields"`
		} `json:"cookies"`
	}
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.Equal(t, "cookies", decoded.Type)
	assert.Contains(t, decoded.Cookies.URL, "https://accounts.google.com/")
	assert.Contains(t, decoded.Cookies.UserAgent, "Macintosh")
	domains := map[string]string{}
	for _, field := range decoded.Cookies.Fields {
		require.Len(t, field.Sources, 1)
		assert.Equal(t, "cookie", field.Sources[0].Type)
		assert.Equal(t, field.ID, field.Sources[0].Name)
		assert.Equal(t, field.ID != "COMPASS", field.Required)
		domains[field.ID] = field.Sources[0].CookieDomain
	}
	assert.Equal(t, map[string]string{
		"COMPASS": "chat.google.com", "OSID": "chat.google.com",
		"SID": ".google.com", "SSID": ".google.com", "HSID": ".google.com",
	}, domains)

	_, err = process.(bridgev2.LoginProcessCookies).SubmitCookies(context.Background(), map[string]string{"SID": "x"})
	assert.ErrorContains(t, err, "SSID, OSID, HSID")
}

func TestSendTargets(t *testing.T) {
	root := &database.Message{ID: "root", Metadata: &MessageMetadata{TopicID: "root"}}
	reply := &database.Message{ID: "reply", ThreadRoot: "root", Metadata: &MessageMetadata{TopicID: "root"}}
	lone := &database.Message{ID: "lone", Metadata: &MessageMetadata{TopicID: "lone"}}
	threads := &PortalMetadata{ThreadsEnabled: true}

	check := func(meta *PortalMetadata, threadRoot, replyTo *database.Message, wantTopic string, wantReply *database.Message) {
		t.Helper()
		topic, target := sendTargets(meta, threadRoot, replyTo)
		assert.Equal(t, wantTopic, topic)
		assert.Equal(t, wantReply, target)
	}
	check(threads, nil, nil, "", nil)
	check(threads, root, nil, "root", nil)
	check(threads, root, reply, "root", reply)
	check(threads, nil, reply, "root", nil)
	check(threads, nil, lone, "", lone)
	check(&PortalMetadata{}, nil, lone, "", lone)
	check(&PortalMetadata{}, root, nil, "", root)
}

func TestMessageMetadata(t *testing.T) {
	meta := messageMetadata(&proto.Message{Id: &proto.MessageId{MessageId: pb.String("m")}})
	assert.Equal(t, "m", meta.TopicID)
}
