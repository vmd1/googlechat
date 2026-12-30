// Package connector implements a bridgev2 network connector for Google Chat.
package connector

import (
	"context"
	_ "embed"
	"strings"
	"text/template"
	"time"

	up "go.mau.fi/util/configupgrade"
	"gopkg.in/yaml.v3"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow"
)

const defaultMaxFileSize = 100 * 1024 * 1024

// Connector is the Google Chat network connector.
type Connector struct {
	Bridge *bridgev2.Bridge
	Config Config

	maxFileSize int64
	// newAPIClient is replaced in tests.
	newAPIClient func(cookies gchatmeow.Cookies, userAgent string) *gchatmeow.Client
}

var (
	_ bridgev2.NetworkConnector            = (*Connector)(nil)
	_ bridgev2.ConfigValidatingNetwork     = (*Connector)(nil)
	_ bridgev2.MaxFileSizeingNetwork       = (*Connector)(nil)
	_ bridgev2.IdentifierValidatingNetwork = (*Connector)(nil)
)

//go:embed example-config.yaml
var exampleConfig string

// Config is the network section of the config file.
type Config struct {
	DisplaynameTemplate string `yaml:"displayname_template"`
	UserAgent           string `yaml:"user_agent"`
	InitialChatSync     int    `yaml:"initial_chat_sync"`
	ThreadReplyLimit    int    `yaml:"thread_reply_limit"`

	displaynameTemplate *template.Template
}

type umConfig Config

func (c *Config) UnmarshalYAML(node *yaml.Node) error {
	err := node.Decode((*umConfig)(c))
	if err != nil {
		return err
	}
	c.displaynameTemplate, err = template.New("displayname").Parse(c.DisplaynameTemplate)
	return err
}

// DisplaynameParams are the fields available in the displayname template.
type DisplaynameParams struct {
	FullName  string
	FirstName string
	LastName  string
	Email     string
}

// FormatDisplayname applies the displayname template.
func (c *Config) FormatDisplayname(params DisplaynameParams) string {
	if params.FullName == "" {
		params.FullName = strings.TrimSpace(params.FirstName + " " + params.LastName)
	}
	if params.FullName == "" {
		params.FullName = params.Email
	}
	if params.FirstName == "" {
		params.FirstName = strings.TrimSpace(strings.TrimSuffix(params.FullName, params.LastName))
	}
	if c.displaynameTemplate == nil {
		return params.FullName
	}
	var out strings.Builder
	if err := c.displaynameTemplate.Execute(&out, params); err != nil {
		return params.FullName
	}
	return strings.TrimSpace(out.String())
}

func upgradeConfig(helper up.Helper) {
	helper.Copy(up.Str, "displayname_template")
	helper.Copy(up.Str, "user_agent")
	helper.Copy(up.Int, "initial_chat_sync")
	helper.Copy(up.Int, "thread_reply_limit")
}

func (c *Connector) GetConfig() (string, any, up.Upgrader) {
	return exampleConfig, &c.Config, up.SimpleUpgrader(upgradeConfig)
}

func (c *Connector) ValidateConfig() error {
	if c.Config.displaynameTemplate == nil {
		var err error
		c.Config.displaynameTemplate, err = template.New("displayname").Parse(c.Config.DisplaynameTemplate)
		return err
	}
	return nil
}

func (c *Connector) SetMaxFileSize(maxSize int64) {
	c.maxFileSize = maxSize
}

func (c *Connector) Init(bridge *bridgev2.Bridge) {
	c.Bridge = bridge
	if c.maxFileSize <= 0 {
		c.maxFileSize = defaultMaxFileSize
	}
	if c.newAPIClient == nil {
		c.newAPIClient = gchatmeow.NewClient
	}
	status.BridgeStateHumanErrors.Update(status.BridgeStateErrorMap{
		stateBadCredentials: "Google Chat rejected the cookies, please log in again",
		stateDisconnected:   "Disconnected from Google Chat, reconnecting",
	})
}

func (c *Connector) Start(context.Context) error {
	return nil
}

func (c *Connector) GetName() bridgev2.BridgeName {
	return bridgev2.BridgeName{
		DisplayName:          "Google Chat",
		NetworkURL:           "https://chat.google.com",
		NetworkIcon:          "mxc://maunium.net/BDIWAQcbpPGASPUUBuEGWXnQ",
		NetworkID:            "googlechat",
		BeeperBridgeType:     "googlechat",
		DefaultPort:          29320,
		DefaultCommandPrefix: "!gc",
	}
}

func (c *Connector) GetCapabilities() *bridgev2.NetworkGeneralCapabilities {
	return &bridgev2.NetworkGeneralCapabilities{
		// Messages with several attachments become several Matrix events.
		DeleteAllParts:       true,
		TypingRepeatInterval: 5 * time.Second,
	}
}

func (c *Connector) GetBridgeInfoVersion() (info, capabilities int) {
	return 1, 1
}

func (c *Connector) ValidateUserID(userID networkid.UserID) bool {
	return userID != "" && strings.Trim(string(userID), "0123456789") == ""
}

// UserLoginMetadata is stored with each login.
type UserLoginMetadata struct {
	Cookies   gchatmeow.Cookies `json:"cookies"`
	UserAgent string            `json:"user_agent,omitempty"`
}

// PortalMetadata is stored with each portal.
type PortalMetadata struct {
	// Revision is the group revision up to which events have been handled.
	Revision       int64 `json:"revision,omitempty"`
	ThreadsOnly    bool  `json:"threads_only,omitempty"`
	ThreadsEnabled bool  `json:"threads_enabled,omitempty"`
}

// MessageMetadata is stored with each bridged message part.
type MessageMetadata struct {
	TopicID        string `json:"topic_id,omitempty"`
	LastEditTime   int64  `json:"last_edit_time,omitempty"`
	HasAttachments bool   `json:"has_attachments,omitempty"`
}

func (c *Connector) GetDBMetaTypes() database.MetaTypes {
	return database.MetaTypes{
		Portal:    func() any { return &PortalMetadata{} },
		Message:   func() any { return &MessageMetadata{} },
		UserLogin: func() any { return &UserLoginMetadata{} },
	}
}
