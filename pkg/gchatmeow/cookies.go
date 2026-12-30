package gchatmeow

// Cookies are the browser cookies of a chat.google.com session.
type Cookies struct {
	COMPASS string `json:"compass,omitempty"`
	SSID    string `json:"ssid"`
	SID     string `json:"sid"`
	OSID    string `json:"osid"`
	HSID    string `json:"hsid"`
}

// CookieNames lists the cookies the bridge asks for at login.
var CookieNames = []string{"COMPASS", "SSID", "SID", "OSID", "HSID"}

// CookieIsRequired reports whether login fails without the cookie. COMPASS is
// optional because registering the event channel issues a fresh one.
func CookieIsRequired(name string) bool {
	return name != "COMPASS"
}

// CookieDomain returns the domain Google sets the cookie on.
func CookieDomain(name string) string {
	switch name {
	case "COMPASS", "OSID":
		// Cookies with these names are also set on other subdomains, only
		// the chat.google.com ones work.
		return "chat.google.com"
	default:
		return ".google.com"
	}
}

func (c *Cookies) field(name string) *string {
	switch name {
	case "COMPASS":
		return &c.COMPASS
	case "SSID":
		return &c.SSID
	case "SID":
		return &c.SID
	case "OSID":
		return &c.OSID
	case "HSID":
		return &c.HSID
	}
	return nil
}

// Get returns the value of the named cookie.
func (c *Cookies) Get(name string) string {
	if ptr := c.field(name); ptr != nil {
		return *ptr
	}
	return ""
}

// Set sets the value of the named cookie. Unknown names are ignored.
func (c *Cookies) Set(name, value string) {
	if ptr := c.field(name); ptr != nil {
		*ptr = value
	}
}

// Missing returns the names of required cookies which have no value.
func (c *Cookies) Missing() (missing []string) {
	for _, name := range CookieNames {
		if CookieIsRequired(name) && c.Get(name) == "" {
			missing = append(missing, name)
		}
	}
	return
}
