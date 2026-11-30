package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSnapshotFlow(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	const password = "hunter2"

	mux := http.NewServeMux()
	authed := func(r *http.Request) bool {
		ck, err := r.Cookie("sysauth")
		return err == nil && ck.Value == "session-ok"
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/loginStatus.cgi", func(w http.ResponseWriter, r *http.Request) {
		state := "0"
		if authed(r) {
			state = "1"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"expires":"600","loginToken":"` + token + `","token":"x","islogin":"` + state + `","wizard":"1"}`))
	})
	mux.HandleFunc("/login.cgi", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", 400)
			return
		}
		if got := r.FormValue("luci_username"); got != arcMD5("admin") {
			http.Error(w, "bad username hash", 403)
			return
		}
		if got := r.FormValue("luci_password"); got != luciPassword(password, token) {
			http.Error(w, "bad password hash", 403)
			return
		}
		if r.FormValue("luci_token") != token {
			http.Error(w, "bad token", 403)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "sysauth", Value: "session-ok", Path: "/"})
		http.Redirect(w, r, "/", http.StatusFound)
	})
	mux.HandleFunc("/cgi/cgi_owl.js", func(w http.ResponseWriter, r *http.Request) {
		if !authed(r) {
			http.Error(w, `{"model":"CR1000A"}`, http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(owlFixture))
	})

	srv := httptest.NewTLSServer(mux)
	defer srv.Close()

	c, err := New(Config{
		BaseURL:  srv.URL,
		Username: "admin",
		Password: password,
		Insecure: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The test server's certificate is self-signed, so Insecure is set above.
	snap, err := c.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Devices) != 2 {
		t.Fatalf("devices = %d, want 2", len(snap.Devices))
	}
	st, ok := snap.Stations["aa:bb:cc:dd:ee:ff"]
	if !ok || !st.Online || st.Band != "5G" || st.IP != "192.168.1.50" {
		t.Fatalf("unexpected station: %+v", st)
	}
	if c.Session() != "session-ok" {
		t.Fatalf("session not stored: %q", c.Session())
	}

	// A stale session should be refreshed automatically.
	c.SetSession("stale")
	if _, err := c.Snapshot(context.Background()); err != nil {
		t.Fatalf("snapshot with stale session: %v", err)
	}
	if c.Session() != "session-ok" {
		t.Fatalf("session was not refreshed: %q", c.Session())
	}
}

func TestLoginWrongPassword(t *testing.T) {
	// Validating the generated hash against the router's algorithm is covered
	// by the constants in parse_test.go; here we only ensure a rejection is
	// reported and no session is stored.
	mux := http.NewServeMux()
	mux.HandleFunc("/loginStatus.cgi", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"loginToken":"0123456789abcdef0123456789abcdef","islogin":"0"}`))
	})
	mux.HandleFunc("/login.cgi", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusForbidden)
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()

	c, _ := New(Config{BaseURL: srv.URL, Password: "x", Insecure: true})
	err := c.Login(context.Background())
	if err == nil {
		t.Fatal("expected login failure")
	}
	if !strings.Contains(err.Error(), "sysauth") {
		t.Fatalf("unexpected error: %v", err)
	}
}
