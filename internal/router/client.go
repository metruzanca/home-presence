// Package router talks to the Verizon CR1000A web UI API.
//
// The API is undocumented. It is a set of CGI endpoints that return JavaScript
// files made of addROD("key", <json>); calls. Authentication is a form login
// with a token-bound hash, after which the router sets a sysauth cookie.
package router

import (
	"context"
	"crypto/md5"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

//go:embed fios_root_ca.pem
var fiosRootCA []byte

// ErrUnauthorized means the router rejected the session and a new login is needed.
var ErrUnauthorized = errors.New("router: unauthorized")

// Config configures a Client.
type Config struct {
	BaseURL   string
	Username  string
	Password  string
	CertName  string // DNS name to require in the router certificate
	CACertPEM []byte
	Insecure  bool
	Timeout   time.Duration
}

// Device is one known device from known_device_list.
type Device struct {
	MAC        string
	IP         string
	Hostname   string
	Name       string
	Vendor     string
	UIType     string
	UIModel    string
	Activity   string
	FirstSeen  time.Time
	LastActive time.Time
}

// Station is one associated station from dump_toplogy_station_info.
type Station struct {
	MAC         string
	IP          string
	Online      bool
	Band        string
	Signal      int
	SNR         int
	LinkRate    int
	LastConnect time.Time
}

// Snapshot is one poll of the router.
type Snapshot struct {
	TakenAt  time.Time
	Devices  []Device
	Stations map[string]Station
}

// Client is a CR1000A API client. It is safe for concurrent use.
type Client struct {
	cfg  Config
	http *http.Client
	jar  http.CookieJar

	mu       sync.Mutex
	lastTry  time.Time
	failures int

	onSession func(string)
	log       *slog.Logger
}

// New builds a client. certPEM overrides the embedded Verizon root CA.
func New(cfg Config) (*Client, error) {
	base, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse router url: %w", err)
	}
	if base.Scheme == "" {
		base.Scheme = "https"
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 12 * time.Second
	}
	if cfg.Username == "" {
		cfg.Username = "admin"
	}

	pool := x509.NewCertPool()
	pem := fiosRootCA
	if len(cfg.CACertPEM) > 0 {
		pem = cfg.CACertPEM
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("router: no usable CA certificates")
	}

	// The router certificate is issued for mynetworksettings.com, but the
	// handshake must use the LAN address as SNI. Overriding SNI with the
	// certificate name makes login.cgi reject the request on this firmware, so
	// verify the chain and certificate name manually against the pinned CA.
	tlsCfg := &tls.Config{
		RootCAs:            pool,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true,
	}
	if !cfg.Insecure {
		certName := cfg.CertName
		tlsCfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("router: no peer certificate")
			}
			opts := x509.VerifyOptions{
				Roots:         pool,
				DNSName:       certName,
				Intermediates: x509.NewCertPool(),
			}
			for _, cert := range cs.PeerCertificates[1:] {
				opts.Intermediates.AddCert(cert)
			}
			_, err := cs.PeerCertificates[0].Verify(opts)
			return err
		}
	}

	jar, _ := cookiejar.New(nil)
	return &Client{
		cfg: cfg,
		jar: jar,
		http: &http.Client{
			Timeout: cfg.Timeout,
			Jar:     jar,
			Transport: &http.Transport{
				TLSClientConfig:     tlsCfg,
				ForceAttemptHTTP2:   true,
				MaxIdleConnsPerHost: 2,
				IdleConnTimeout:     90 * time.Second,
			},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("router: too many redirects")
				}
				return nil
			},
		},
		log: slog.Default(),
	}, nil
}

// SetLogger sets the logger used for warnings.
func (c *Client) SetLogger(l *slog.Logger) { c.log = l }

// OnSession registers a callback run whenever a new sysauth cookie is obtained.
func (c *Client) OnSession(fn func(string)) { c.onSession = fn }

// SetSession restores a previously persisted sysauth cookie.
func (c *Client) SetSession(v string) {
	if v == "" {
		return
	}
	c.jar.SetCookies(c.base(), []*http.Cookie{{Name: "sysauth", Value: v, Path: "/"}})
}

// Session returns the current sysauth cookie value, if any.
func (c *Client) Session() string {
	for _, ck := range c.jar.Cookies(c.base()) {
		if ck.Name == "sysauth" {
			return ck.Value
		}
	}
	return ""
}

func (c *Client) base() *url.URL {
	u, _ := url.Parse(c.cfg.BaseURL)
	if u.Scheme == "" {
		u.Scheme = "https"
	}
	return u
}

func (c *Client) url(path string) string {
	return strings.TrimRight(c.cfg.BaseURL, "/") + "/" + strings.TrimLeft(path, "/")
}

// Login authenticates and stores the sysauth cookie.
func (c *Client) Login(ctx context.Context) error {
	c.mu.Lock()
	if time.Since(c.lastTry) < 45*time.Second && c.failures > 0 {
		c.mu.Unlock()
		return fmt.Errorf("router: login backoff active")
	}
	c.lastTry = time.Now()
	c.mu.Unlock()

	err := c.doLogin(ctx)
	c.mu.Lock()
	if err != nil {
		c.failures++
	} else {
		c.failures = 0
	}
	c.mu.Unlock()
	return err
}

func (c *Client) doLogin(ctx context.Context) error {
	status, err := c.getJSON(ctx, "/loginStatus.cgi")
	if err != nil {
		return fmt.Errorf("loginStatus: %w", err)
	}
	token, _ := status["loginToken"].(string)
	if len(token) != 32 {
		return fmt.Errorf("loginStatus: unexpected token %q", token)
	}

	form := url.Values{
		"luci_username":   {arcMD5(c.cfg.Username)},
		"luci_password":   {luciPassword(c.cfg.Password, token)},
		"luci_view":       {"Mobile"},
		"luci_token":      {strings.ToLower(token)},
		"luci_keep_login": {"1"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/login.cgi"), strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	c.prepare(req)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	// The success signal is the sysauth cookie plus loginStatus, not the HTTP
	// status: redirect targets differ between firmware builds.
	sess := c.Session()
	if sess == "" {
		return fmt.Errorf("login: no sysauth cookie (status %d): %s", resp.StatusCode, snippet(body))
	}

	// Confirm the session really works; some firmwares return 200 with an error page.
	after, err := c.getJSON(ctx, "/loginStatus.cgi")
	if err != nil {
		return fmt.Errorf("login check: %w", err)
	}
	if isLogin, _ := after["islogin"].(string); isLogin != "1" {
		return fmt.Errorf("login: router still reports logged out")
	}
	if c.onSession != nil {
		c.onSession(sess)
	}
	c.log.Info("router login ok")
	return nil
}

func (c *Client) prepare(req *http.Request) {
	req.Header.Set("User-Agent", "home-presence/1.0")
	req.Header.Set("Referer", strings.TrimRight(c.cfg.BaseURL, "/")+"/")
	req.Header.Set("Accept", "application/json, text/plain, */*")
}

func (c *Client) getJSON(ctx context.Context, path string) (map[string]any, error) {
	body, status, err := c.get(ctx, path)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("status %d: %s", status, snippet(body))
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out, nil
}

func (c *Client) get(ctx context.Context, path string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(path), nil)
	if err != nil {
		return nil, 0, err
	}
	c.prepare(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

// Probe checks reachability, TLS trust and login state without authenticating.
func (c *Client) Probe(ctx context.Context) (map[string]any, error) {
	return c.getJSON(ctx, "/loginStatus.cgi")
}

// Snapshot polls cgi_owl.js once and returns the device and station tables.
func (c *Client) Snapshot(ctx context.Context) (*Snapshot, error) {
	if c.Session() == "" {
		if err := c.Login(ctx); err != nil {
			return nil, err
		}
	}
	body, err := c.fetchAuthed(ctx, "/cgi/cgi_owl.js")
	if err != nil {
		return nil, err
	}

	devices, devErr := parseKnownDevices(string(body))
	stations, stErr := parseStations(string(body))
	if stErr != nil {
		// Some firmware builds only expose station info on the basic page.
		if alt, err := c.fetchAuthed(ctx, "/cgi/cgi_basic.js"); err == nil {
			if s, err := parseStations(string(alt)); err == nil {
				stations = s
				stErr = nil
			}
		}
	}
	if devErr != nil && stErr != nil {
		// A login page is served with 200 on some firmware versions. Refresh
		// the session and retry once before reporting a failure.
		c.clearSession()
		if err := c.Login(ctx); err != nil {
			return nil, fmt.Errorf("re-login after unparsable page: %w", err)
		}
		body, err = c.fetchAuthed(ctx, "/cgi/cgi_owl.js")
		if err != nil {
			return nil, err
		}
		devices, devErr = parseKnownDevices(string(body))
		stations, stErr = parseStations(string(body))
		if devErr != nil && stErr != nil {
			return nil, ErrUnauthorized
		}
	}

	if stErr != nil {
		// Without a station table every device would look offline and every
		// person would be marked away. Fail the poll instead of recording
		// false departures.
		return nil, fmt.Errorf("station table unavailable: %w", stErr)
	}

	snap := &Snapshot{
		TakenAt:  time.Now(),
		Stations: make(map[string]Station, len(stations)),
	}
	for _, s := range stations {
		mac := normalizeMAC(strOf(s, "station_mac"))
		if mac == "" {
			continue
		}
		snap.Stations[mac] = Station{
			MAC:         mac,
			IP:          strOf(s, "station_ip"),
			Online:      boolOf(s, "online"),
			Band:        strOf(s, "connect_type"),
			Signal:      intOf(s, "signal_strength"),
			SNR:         intOf(s, "snr"),
			LinkRate:    firstInt(s, "link_rate", "tx_link_rate"),
			LastConnect: unixOf(s, "last_connect"),
		}
	}
	for _, d := range devices {
		mac := normalizeMAC(strOf(d, "mac"))
		if mac == "" {
			continue
		}
		snap.Devices = append(snap.Devices, Device{
			MAC:        mac,
			IP:         strOf(d, "ip", "activity_ip"),
			Hostname:   strOf(d, "hostname"),
			Name:       strOf(d, "name", "suggested_name"),
			Vendor:     strOf(d, "mac_vendor", "ui_manufacturer"),
			UIType:     strOf(d, "ui_type", "dev_class"),
			UIModel:    strOf(d, "ui_model", "device_model"),
			Activity:   strOf(d, "activity"),
			FirstSeen:  unixOf(d, "time_first_seen"),
			LastActive: unixOf(d, "time_last_active"),
		})
	}
	return snap, nil
}

func firstInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if v := intOf(m, k); v != 0 {
			return v
		}
	}
	return 0
}

func (c *Client) fetchAuthed(ctx context.Context, path string) ([]byte, error) {
	body, status, err := c.get(ctx, path)
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		c.clearSession()
		if err := c.Login(ctx); err != nil {
			return nil, err
		}
		body, status, err = c.get(ctx, path)
		if err != nil {
			return nil, err
		}
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GET %s: status %d: %s", path, status, snippet(body))
	}
	return body, nil
}

func (c *Client) clearSession() {
	c.jar.SetCookies(c.base(), []*http.Cookie{{Name: "sysauth", Value: "", Path: "/", MaxAge: -1}})
}

// arcMD5 reproduces the router's ArcMD5: sha512(md5_hex(s)).
func arcMD5(s string) string {
	sum := md5.Sum([]byte(s))
	inner := hex.EncodeToString(sum[:])
	outer := sha512.Sum512([]byte(inner))
	return hex.EncodeToString(outer[:])
}

// luciPassword binds the password hash to the per-login token.
func luciPassword(password, token string) string {
	material := token + arcMD5(password)
	sum := sha512.Sum512([]byte(material))
	return hex.EncodeToString(sum[:])
}

func normalizeMAC(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", ":")
	return s
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	return s
}
