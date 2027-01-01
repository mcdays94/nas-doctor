package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
	"github.com/mcdays94/nas-doctor/internal/fleet"
	"github.com/mcdays94/nas-doctor/internal/storage"
)

// planted marks every secret the tests store, so that a leak is one
// strings.Contains away.
const planted = "PLANTED"

// settingsWithSecrets has a distinct secret in every place one can be saved.
func settingsWithSecrets() Settings {
	st := defaultSettings()
	st.APIKey = "nd-" + planted + "-own"
	st.Access.RequireSignIn = false
	st.Proxmox = SettingsProxmox{Enabled: true, URL: "https://pve.lan:8006", TokenID: "root@pam!nd", Secret: planted + "-pve"}
	st.Kubernetes = SettingsKubernetes{Enabled: true, URL: "https://k8s.lan:6443", Token: planted + "-k8s"}
	st.Notifications.Webhooks = []internal.WebhookConfig{
		{Name: "Discord", Type: "discord", Enabled: true, URL: "https://discord.com/api/webhooks/1/" + planted + "-discord"},
		{Name: "Home", Type: "generic", Enabled: true, URL: "http://ha.lan:8123/api/webhook/" + planted + "-home",
			Secret: planted + "-hmac", Headers: map[string]string{"X-Token": planted + "-hook-header"}},
	}
	st.LogPush.Destinations = []LogForwardDestination{
		{Name: "Loki", Type: "loki", URL: "http://loki.lan:3100", Enabled: true, Headers: map[string]string{"X-Scope-OrgID": planted + "-loki"}},
	}
	st.ServiceChecks.Checks = []internal.ServiceCheckConfig{
		{Name: "App", Type: "http", Target: "https://app.lan/health", Enabled: true, IntervalSec: 300, TimeoutSec: 5,
			FailureThreshold: 1, FailureSeverity: internal.SeverityWarning, ExpectedMin: 200, ExpectedMax: 399,
			Headers: map[string]string{"Authorization": "Bearer " + planted + "-check"}},
	}
	st.Fleet = []internal.RemoteServer{
		{ID: "srv-1", Name: "Backup", URL: "http://backup.lan:8060", Enabled: true, APIKey: "nd-" + planted + "-peer",
			Headers: map[string]string{"CF-Access-Client-Secret": planted + "-cf"}},
	}
	return st
}

// serverWith returns a server whose stored settings are st.
func serverWith(t *testing.T, st Settings) *Server {
	t.Helper()
	srv := &Server{store: storage.NewFakeStore(), logger: slog.Default(), version: "test", startTime: time.Now(), fleet: fleet.New(slog.Default())}
	if _, err := srv.updateSettings(func(s *Settings) error { *s = st; return nil }); err != nil {
		t.Fatal(err)
	}
	srv.fleet.SetServers(st.Fleet)
	return srv
}

func send(srv *Server, method, path, body string, mut func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if mut != nil {
		mut(req)
	}
	rr := httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, req)
	return rr
}

// asJSON is the stored form of st, for comparing what was saved.
func asJSON(t *testing.T, st Settings) string {
	t.Helper()
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestSecrets_AreNeverSentBack is the regression test for the settings
// endpoint handing the Proxmox token, the Kubernetes token, webhook
// addresses and every stored header to anyone on the network, which it did
// on every install that had not turned sign-in on.
func TestSecrets_AreNeverSentBack(t *testing.T) {
	open := settingsWithSecrets()
	open.APIKey = ""
	keyForAPI := settingsWithSecrets()
	signIn := settingsWithSecrets()
	signIn.Access.RequireSignIn = true
	localTrusted := signIn
	localTrusted.Access.TrustLocalNetwork = true

	key := keyForAPI.APIKey
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) }
	session := func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: newSessionToken(key, time.Now())})
	}
	fromLAN := func(r *http.Request) { r.RemoteAddr = "192.168.1.20:5000"; r.Host = "192.168.1.5:8060" }

	for name, c := range map[string]struct {
		st     Settings
		mut    func(*http.Request)
		ownKey bool // may read NAS Doctor's own key
	}{
		"no key":                       {open, nil, false},
		"key, sign-in off":             {keyForAPI, nil, false},
		"key, sign-in off, with it":    {keyForAPI, bearer, true},
		"sign-in, session":             {signIn, session, true},
		"sign-in, key":                 {signIn, bearer, true},
		"sign-in, local network, none": {localTrusted, fromLAN, false},
	} {
		srv := serverWith(t, c.st)
		for _, req := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/v1/settings", ""},
			{http.MethodPut, "/api/v1/settings", `{"cost_per_tb":20}`},
			{http.MethodGet, "/api/v1/fleet/servers", ""},
			{http.MethodGet, "/api/v1/fleet", ""},
			{http.MethodGet, "/api/v1/access", ""},
		} {
			rr := send(srv, req.method, req.path, req.body, c.mut)
			if rr.Code != http.StatusOK {
				t.Errorf("%s: %s %s = %d: %s", name, req.method, req.path, rr.Code, rr.Body.String())
				continue
			}
			body := rr.Body.String()
			if req.path == "/api/v1/settings" {
				if got := strings.Contains(body, key); got != c.ownKey {
					t.Errorf("%s: %s %s returned the API key = %v, want %v", name, req.method, req.path, got, c.ownKey)
				}
			}
			if i := strings.Index(strings.ReplaceAll(body, key, ""), planted); i >= 0 {
				rest := strings.ReplaceAll(body, key, "")[i:]
				t.Errorf("%s: %s %s leaks %.24s…", name, req.method, req.path, rest)
			}
		}
	}
}

// TestSecrets_SurviveASave: the Settings page saves what it was sent, so the
// placeholders it holds must turn back into exactly what was stored.
func TestSecrets_SurviveASave(t *testing.T) {
	srv := serverWith(t, settingsWithSecrets())
	before := asJSON(t, srv.getSettings())

	page := send(srv, http.MethodGet, "/api/v1/settings", "", nil)
	if rr := send(srv, http.MethodPut, "/api/v1/settings", page.Body.String(), nil); rr.Code != http.StatusOK {
		t.Fatalf("saving the page as loaded = %d: %s", rr.Code, rr.Body.String())
	}
	servers := send(srv, http.MethodGet, "/api/v1/fleet/servers", "", nil)
	if rr := send(srv, http.MethodPut, "/api/v1/fleet/servers", servers.Body.String(), nil); rr.Code != http.StatusOK {
		t.Fatalf("saving the fleet as loaded = %d: %s", rr.Code, rr.Body.String())
	}
	if after := asJSON(t, srv.getSettings()); after != before {
		t.Errorf("a save that changed nothing changed the stored settings\nbefore %s\nafter  %s", before, after)
	}
	if got := srv.fleet.GetServers(); len(got) != 1 || got[0].APIKey != "nd-"+planted+"-peer" {
		t.Errorf("the fleet poller was given a placeholder: %+v", got)
	}

	// The same page, left open while the container restarts.
	again := &Server{store: srv.store, logger: slog.Default(), version: "test", startTime: time.Now()}
	if rr := send(again, http.MethodPut, "/api/v1/settings", page.Body.String(), nil); rr.Code != http.StatusOK {
		t.Errorf("saving after a restart = %d: %s", rr.Code, rr.Body.String())
	}
	if after := asJSON(t, again.getSettings()); after != before {
		t.Errorf("a save after a restart changed the stored settings")
	}
}

// TestSecrets_FollowTheirWebhook: a secret belongs to its entry, whatever
// the entry is called and wherever it is in the list.
func TestSecrets_FollowTheirWebhook(t *testing.T) {
	srv := serverWith(t, settingsWithSecrets())
	var page struct {
		Notifications struct {
			Webhooks []map[string]any `json:"webhooks"`
		} `json:"notifications"`
	}
	if err := json.Unmarshal(send(srv, http.MethodGet, "/api/v1/settings", "", nil).Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	hooks := page.Notifications.Webhooks
	if got := hooks[0]["url"].(string); !strings.HasPrefix(got, "https://discord.com/"+storedMark) {
		t.Errorf("a hidden webhook address should still say where it goes, got %q", got)
	}

	// Renamed, and moved in front of a new one; the Discord one is removed.
	hooks[1]["name"] = "Home Assistant"
	hooks[0] = map[string]any{"name": "New", "type": "ntfy", "enabled": true, "url": "https://ntfy.sh/topic"}
	hooks[0], hooks[1] = hooks[1], hooks[0]
	body, _ := json.Marshal(page)
	if rr := send(srv, http.MethodPut, "/api/v1/settings", string(body), nil); rr.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rr.Code, rr.Body.String())
	}
	got := srv.getSettings().Notifications.Webhooks
	want := settingsWithSecrets().Notifications.Webhooks[1]
	want.Name = "Home Assistant"
	if len(got) != 2 || !reflect.DeepEqual(got[0], want) || got[1].URL != "https://ntfy.sh/topic" {
		t.Errorf("webhooks after the save = %+v", got)
	}

	// Clearing a secret clears it. Typing a new one replaces it.
	hooks[0]["secret"] = ""
	hooks[0]["headers"] = map[string]any{"X-Token": "new"}
	body, _ = json.Marshal(page)
	if rr := send(srv, http.MethodPut, "/api/v1/settings", string(body), nil); rr.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rr.Code, rr.Body.String())
	}
	if wh := srv.getSettings().Notifications.Webhooks[0]; wh.Secret != "" || wh.Headers["X-Token"] != "new" || wh.URL != want.URL {
		t.Errorf("after clearing the secret and replacing the header: %+v", wh)
	}
}

// TestSecrets_StayWithTheirAddress: hiding a token is worth little if anyone
// can change the address it is sent to and wait for it to arrive.
func TestSecrets_StayWithTheirAddress(t *testing.T) {
	// edit applies a change to the settings document as the page holds it.
	type doc = map[string]any
	at := func(d doc, list, items string, i int) doc { return d[list].(doc)[items].([]any)[i].(doc) }

	for name, c := range map[string]struct {
		move, retype func(doc)
		same         func(doc) // a change of address that stays on the same server
	}{
		"proxmox": {
			move:   func(d doc) { d["proxmox"].(doc)["url"] = "https://other.lan:8006" },
			retype: func(d doc) { d["proxmox"].(doc)["secret"] = "typed" },
			same:   func(d doc) { d["proxmox"].(doc)["url"] = "https://PVE.lan:8006/" },
		},
		"proxmox, secret left out": {
			move:   func(d doc) { p := d["proxmox"].(doc); p["url"] = "https://other.lan:8006"; delete(p, "secret") },
			retype: func(d doc) { d["proxmox"].(doc)["secret"] = "typed" },
			same:   func(d doc) { delete(d["proxmox"].(doc), "secret") },
		},
		"kubernetes": {
			move:   func(d doc) { d["kubernetes"].(doc)["url"] = "https://k8s.lan:9999" },
			retype: func(d doc) { d["kubernetes"].(doc)["token"] = "typed" },
			same:   func(d doc) { d["kubernetes"].(doc)["alias"] = "Lab" },
		},
		"webhook header and signing secret": {
			move: func(d doc) { at(d, "notifications", "webhooks", 1)["url"] = "http://other.lan/hook" },
			retype: func(d doc) {
				wh := at(d, "notifications", "webhooks", 1)
				wh["secret"], wh["headers"] = "typed", doc{"X-Token": "typed"}
			},
			same: func(d doc) { at(d, "notifications", "webhooks", 1)["url"] = "http://ha.lan:8123/api/webhook/another" },
		},
		"log destination": {
			move:   func(d doc) { at(d, "log_push", "destinations", 0)["url"] = "http://other.lan:3100" },
			retype: func(d doc) { at(d, "log_push", "destinations", 0)["headers"] = doc{"X-Scope-OrgID": "typed"} },
			same:   func(d doc) { at(d, "log_push", "destinations", 0)["url"] = "http://loki.lan:3100/" },
		},
		"service check": {
			move:   func(d doc) { at(d, "service_checks", "checks", 0)["target"] = "https://other.lan/health" },
			retype: func(d doc) { at(d, "service_checks", "checks", 0)["headers"] = doc{"Authorization": "typed"} },
			same:   func(d doc) { at(d, "service_checks", "checks", 0)["target"] = "https://app.lan/ready" },
		},
	} {
		srv := serverWith(t, settingsWithSecrets())
		load := func() doc {
			var d doc
			if err := json.Unmarshal(send(srv, http.MethodGet, "/api/v1/settings", "", nil).Body.Bytes(), &d); err != nil {
				t.Fatal(err)
			}
			return d
		}
		save := func(d doc) *httptest.ResponseRecorder {
			body, _ := json.Marshal(d)
			return send(srv, http.MethodPut, "/api/v1/settings", string(body), nil)
		}
		before := asJSON(t, srv.getSettings())

		d := load()
		c.move(d)
		rr := save(d)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "Enter it again") {
			t.Errorf("%s: a new address with the old secret = %d %s, want 400 asking for it", name, rr.Code, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), planted) {
			t.Errorf("%s: the refusal repeats the secret: %s", name, rr.Body.String())
		}
		if asJSON(t, srv.getSettings()) != before {
			t.Errorf("%s: a refused save changed the settings", name)
		}
		c.retype(d)
		if rr := save(d); rr.Code != http.StatusOK {
			t.Errorf("%s: a new address with the secret entered again = %d: %s", name, rr.Code, rr.Body.String())
		}

		srv = serverWith(t, settingsWithSecrets())
		d = load()
		c.same(d)
		if rr := save(d); rr.Code != http.StatusOK {
			t.Errorf("%s: an edit that stays on the same server = %d: %s", name, rr.Code, rr.Body.String())
		}
	}

	// The fleet list has its own endpoint.
	srv := serverWith(t, settingsWithSecrets())
	list := send(srv, http.MethodGet, "/api/v1/fleet/servers", "", nil).Body.String()
	moved := strings.Replace(list, "http://backup.lan:8060", "http://other.lan:8060", 1)
	if rr := send(srv, http.MethodPut, "/api/v1/fleet/servers", moved, nil); rr.Code != http.StatusBadRequest {
		t.Errorf("fleet server moved with the old key = %d: %s", rr.Code, rr.Body.String())
	}
	if got := srv.getSettings().Fleet; len(got) != 1 || got[0].URL != "http://backup.lan:8060" {
		t.Errorf("a refused fleet save changed the list: %+v", got)
	}
}

// TestSecrets_PlaceholdersCannotBeMixedUp: neither a half-edited
// placeholder nor one moved to another field is ever stored.
func TestSecrets_PlaceholdersCannotBeMixedUp(t *testing.T) {
	srv := serverWith(t, settingsWithSecrets())
	vault := srv.vaultFor(srv.getSettings())
	hidden := vault.hideSecrets(srv.getSettings())
	pve, own := hidden.Proxmox.Secret, hidden.APIKey

	for name, body := range map[string]string{
		"text added to a placeholder":        fmt.Sprintf(`{"proxmox":{"secret":%q}}`, pve+"x"),
		"a placeholder nobody has":           fmt.Sprintf(`{"proxmox":{"secret":%q}}`, storedMark+"0123456789abcdef"),
		"a token as the API key":             fmt.Sprintf(`{"api_key":%q}`, pve),
		"the API key as a token":             fmt.Sprintf(`{"proxmox":{"secret":%q}}`, own),
		"a token as another system's":        fmt.Sprintf(`{"kubernetes":{"token":%q}}`, pve),
		"a webhook address at another place": fmt.Sprintf(`{"notifications":{"webhooks":[{"name":"x","type":"generic","url":%q}]}}`, strings.Replace(hidden.Notifications.Webhooks[0].URL, "discord.com", "other.lan", 1)),
	} {
		before := asJSON(t, srv.getSettings())
		if rr := send(srv, http.MethodPut, "/api/v1/settings", body, nil); rr.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, rr.Code)
		}
		if asJSON(t, srv.getSettings()) != before {
			t.Errorf("%s was stored", name)
		}
	}
}

// TestSecrets_ConnectionTests: the Test buttons send the form as it is, so
// they have to work with placeholders, and only towards the saved address.
func TestSecrets_ConnectionTests(t *testing.T) {
	type seen struct {
		path, header, auth string
	}
	var got atomic.Pointer[seen]
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(&seen{r.URL.Path, r.Header.Get("X-Token"), r.Header.Get("Authorization")})
		_, _ = w.Write([]byte(`{"hostname":"peer","platform":"unraid","data":{"version":"8.2"}}`))
	}))
	defer home.Close()
	var strays atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { strays.Add(1) }))
	defer other.Close()

	st := settingsWithSecrets()
	st.Notifications.Webhooks[1].URL = home.URL + "/hook/" + planted
	st.ServiceChecks.Checks[0].Target = home.URL + "/health"
	st.Fleet[0].URL = home.URL
	st.Proxmox.URL = home.URL
	st.Kubernetes.URL = home.URL
	srv := serverWith(t, st)
	hidden := srv.vaultFor(srv.getSettings()).hideSecrets(srv.getSettings())

	js := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	moveWebhook := hidden.Notifications.Webhooks[1]
	moveWebhook.URL = other.URL + "/hook"
	moveCheck := hidden.ServiceChecks.Checks[0]
	moveCheck.Target = other.URL + "/health"

	for _, c := range []struct {
		name, path   string
		body, moved  string
		header, auth string
	}{
		{"webhook", "/api/v1/settings/test-webhook", js(hidden.Notifications.Webhooks[1]), js(moveWebhook), planted + "-hook-header", ""},
		{"service check", "/api/v1/service-checks/test", js(hidden.ServiceChecks.Checks[0]), js(moveCheck), "", "Bearer " + planted + "-check"},
		{"fleet", "/api/v1/fleet/test",
			js(map[string]any{"url": home.URL, "api_key": hidden.Fleet[0].APIKey}),
			js(map[string]any{"url": other.URL, "api_key": hidden.Fleet[0].APIKey}), "", "Bearer nd-" + planted + "-peer"},
		{"proxmox", "/api/v1/proxmox/test",
			js(map[string]any{"url": home.URL, "token_id": "root@pam!nd", "secret": hidden.Proxmox.Secret}),
			js(map[string]any{"url": other.URL, "token_id": "root@pam!nd", "secret": hidden.Proxmox.Secret}), "", "PVEAPIToken=root@pam!nd=" + planted + "-pve"},
		{"kubernetes", "/api/v1/kubernetes/test",
			js(map[string]any{"url": home.URL, "token": hidden.Kubernetes.Token}),
			js(map[string]any{"url": other.URL, "token": hidden.Kubernetes.Token}), "", "Bearer " + planted + "-k8s"},
	} {
		got.Store(nil)
		rr := send(srv, http.MethodPost, c.path, c.body, nil)
		s := got.Load()
		if rr.Code == http.StatusBadRequest || s == nil {
			t.Errorf("%s: test with the saved secret = %d %s, server reached = %v", c.name, rr.Code, rr.Body.String(), s != nil)
			continue
		}
		if s.header != c.header || s.auth != c.auth {
			t.Errorf("%s: the server was sent %+v, want header %q and auth %q", c.name, *s, c.header, c.auth)
		}
		if c.name == "webhook" && s.path != "/hook/"+planted {
			t.Errorf("webhook test went to %q", s.path)
		}
		if rr := send(srv, http.MethodPost, c.path, c.moved, nil); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: test against another server with the saved secret = %d %s, want 400", c.name, rr.Code, rr.Body.String())
		}
	}
	if n := strays.Load(); n != 0 {
		t.Errorf("another server received %d requests carrying saved secrets", n)
	}
}

// TestSecrets_TurningSignInOnNeedsTheKey: while sign-in is off anyone may
// turn it on. That used to sign them in, with a session made from a key they
// had not seen, and the session could then read it.
func TestSecrets_TurningSignInOnNeedsTheKey(t *testing.T) {
	st := settingsWithSecrets()
	srv := serverWith(t, st)
	rr := send(srv, http.MethodPut, "/api/v1/settings", `{"access":{"require_sign_in":true}}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("turn on = %d: %s", rr.Code, rr.Body.String())
	}
	if sessionCookieFrom(rr) != nil {
		t.Error("turning sign-in on without the key signed the browser in")
	}

	// What the Settings page does: check the key, then turn sign-in on.
	srv = serverWith(t, st)
	login := func(key string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		srv.Router().ServeHTTP(rr, loginRequest(key))
		return rr
	}
	if rr := login("nope"); rr.Code != http.StatusUnauthorized || sessionCookieFrom(rr) != nil {
		t.Errorf("a wrong key while sign-in is off = %d, want 401 and no session", rr.Code)
	}
	rr = login(st.APIKey)
	c := sessionCookieFrom(rr)
	if rr.Code != http.StatusOK || c == nil {
		t.Fatalf("the right key while sign-in is off = %d, session %v", rr.Code, c)
	}
	withCookie := func(r *http.Request) { r.AddCookie(c) }
	if rr := send(srv, http.MethodPut, "/api/v1/settings", `{"access":{"require_sign_in":true}}`, withCookie); rr.Code != http.StatusOK || sessionCookieFrom(rr) == nil {
		t.Errorf("turn on with a session = %d, signed in %v", rr.Code, sessionCookieFrom(rr) != nil)
	}
}

// TestSecrets_NewFieldsAreCovered fills in every text field the settings
// have and fails when one that is named like a secret is sent back as it
// is. It is meant to catch the next integration, not the current ones.
func TestSecrets_NewFieldsAreCovered(t *testing.T) {
	var st Settings
	fillStrings(reflect.ValueOf(&st).Elem())
	srv := serverWith(t, Settings{})
	b, err := json.Marshal(srv.vaultFor(st).hideSecrets(st))
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	notSecret := map[string]bool{
		"proxmox.token_id":                          true, // the token's name
		"backup_monitor.borg[].passphrase_env":      true, // the name of an environment variable
		"backup_monitor.duplicacy[].passphrase_env": true,
	}
	suspicious := regexp.MustCompile(`(?i)(secret|token|passw|passphrase|api_?key|credential|headers)|webhooks\[\]\.url$`)
	found := 0
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				walk(strings.TrimPrefix(path+"."+k, "."), e)
			}
		case []any:
			for _, e := range v {
				walk(path+"[]", e)
			}
		case string:
			if !suspicious.MatchString(path) || notSecret[path] {
				return
			}
			found++
			if strings.Contains(v, planted) {
				t.Errorf("%s is sent to the browser as stored: add it to eachSecret in secrets.go", path)
			}
		}
	}
	walk("", doc)
	if found < 9 {
		t.Errorf("only %d secret fields were looked at; the walk is broken", found)
	}
}

// fillStrings sets every string under v to a distinct value, giving empty
// lists and string maps one entry.
func fillStrings(v reflect.Value) {
	n := 0
	var fill func(v reflect.Value)
	fill = func(v reflect.Value) {
		if !v.CanSet() {
			return
		}
		switch v.Kind() {
		case reflect.String:
			n++
			v.SetString(fmt.Sprintf("%s-%d", planted, n))
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				fill(v.Field(i))
			}
		case reflect.Slice:
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			fill(v.Index(0))
		case reflect.Map:
			if v.Type() == reflect.TypeOf(map[string]string{}) {
				n++
				v.Set(reflect.ValueOf(map[string]string{"K": fmt.Sprintf("%s-%d", planted, n)}))
			}
		}
	}
	fill(v)
}
