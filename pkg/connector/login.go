package connector

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"go.mau.fi/util/l10n"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow"
)

const (
	loginFlowCookies    = "cookies"
	loginStepIDCookies  = "fi.mau.googlechat.login.cookies"
	loginStepIDComplete = "fi.mau.googlechat.login.complete"

	// Going through accounts.google.com means a signed out browser gets the
	// sign-in page rather than a product page.
	loginURL = "https://accounts.google.com/ServiceLogin?continue=https%3A%2F%2Fchat.google.com%2F"
)

var (
	errMissingCookies = bridgev2.RespError{ErrCode: "FI.MAU.GOOGLECHAT.MISSING_COOKIES", Err: "Some required cookies are missing", StatusCode: http.StatusBadRequest}
	errBadCookies     = bridgev2.RespError{ErrCode: "FI.MAU.GOOGLECHAT.BAD_COOKIES", Err: "Google Chat didn't accept those cookies, sign in again and copy fresh ones", StatusCode: http.StatusBadRequest}
)

func (c *Connector) GetLoginFlows() []bridgev2.LoginFlow {
	return []bridgev2.LoginFlow{{
		ID:          loginFlowCookies,
		Name:        l10n.Unlocalized("Google account"),
		Description: l10n.Unlocalized("Sign in to chat.google.com in a browser"),
	}}
}

func (c *Connector) CreateLogin(_ context.Context, user *bridgev2.User, flowID string) (bridgev2.LoginProcess, error) {
	if flowID != loginFlowCookies {
		return nil, bridgev2.ErrInvalidLoginFlowID
	}
	return &cookieLogin{main: c, user: user}, nil
}

func (c *Connector) userAgent() string {
	if c.Config.UserAgent != "" {
		return c.Config.UserAgent
	}
	return gchatmeow.DefaultUserAgent
}

type cookieLogin struct {
	main *Connector
	user *bridgev2.User
}

var _ bridgev2.LoginProcessCookies = (*cookieLogin)(nil)

func (l *cookieLogin) Start(context.Context) (*bridgev2.LoginStep, error) {
	fields := make([]bridgev2.LoginCookieField, len(gchatmeow.CookieNames))
	for i, name := range gchatmeow.CookieNames {
		fields[i] = bridgev2.LoginCookieField{
			ID:       name,
			Required: gchatmeow.CookieIsRequired(name),
			Sources: []bridgev2.LoginCookieFieldSource{{
				Type:         bridgev2.LoginCookieTypeCookie,
				Name:         name,
				CookieDomain: gchatmeow.CookieDomain(name),
			}},
		}
	}
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeCookies,
		StepID:       loginStepIDCookies,
		Instructions: l10n.Unlocalized("Sign in to Google Chat in the browser. If you're doing it by hand, send the COMPASS, SSID, SID, OSID and HSID cookies of chat.google.com as a JSON object, or a cURL command copied from the browser's developer tools."),
		CookiesParams: &bridgev2.LoginCookiesParams{
			URL:               loginURL,
			UserAgent:         l.main.userAgent(),
			UserAgentHints:    []bridgev2.UserAgentHint{bridgev2.UserAgentHintDesktop},
			Fields:            fields,
			WaitForURLPattern: `^https://chat\.google\.com/`,
		},
	}, nil
}

func (l *cookieLogin) Cancel() {}

func (l *cookieLogin) SubmitCookies(ctx context.Context, values map[string]string) (*bridgev2.LoginStep, error) {
	var cookies gchatmeow.Cookies
	for name, value := range values {
		cookies.Set(strings.ToUpper(name), strings.TrimSpace(value))
	}
	if missing := cookies.Missing(); len(missing) > 0 {
		return nil, errMissingCookies.AppendMessage(": %s", strings.Join(missing, ", "))
	}
	api := l.main.newAPIClient(cookies, l.main.userAgent())
	if err := api.RefreshTokens(ctx); errors.Is(err, gchatmeow.ErrNotLoggedIn) {
		return nil, errBadCookies
	} else if err != nil {
		return nil, fmt.Errorf("failed to connect to Google Chat: %w", err)
	}
	self, err := api.GetSelfUserStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get own user ID: %w", err)
	}
	userID := self.GetUserStatus().GetUserId().GetId()
	if userID == "" {
		return nil, errors.New("Google Chat didn't return a user ID")
	}
	name, email := userID, ""
	users, err := api.GetMembers(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get own profile: %w", err)
	} else if len(users) > 0 {
		email = users[0].GetEmail()
		if users[0].GetName() != "" {
			name = users[0].GetName()
		} else if email != "" {
			name = email
		}
	}
	remoteName := email
	if remoteName == "" {
		remoteName = name
	}
	login, err := l.user.NewLogin(ctx, &database.UserLogin{
		ID:         networkid.UserLoginID(userID),
		RemoteName: remoteName,
		RemoteProfile: status.RemoteProfile{
			Name:  name,
			Email: email,
		},
		Metadata: &UserLoginMetadata{Cookies: api.Cookies(), UserAgent: l.main.userAgent()},
	}, &bridgev2.NewLoginParams{DeleteOnConflict: false})
	if err != nil {
		return nil, fmt.Errorf("failed to save login: %w", err)
	}
	login.Client.Connect(login.Log.WithContext(l.main.Bridge.BackgroundCtx))
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeComplete,
		StepID:       loginStepIDComplete,
		Instructions: l10n.Unlocalized(fmt.Sprintf("Logged in as %s", remoteName)),
		CompleteParams: &bridgev2.LoginCompleteParams{
			UserLoginID: login.ID,
			UserLogin:   login,
		},
	}, nil
}
