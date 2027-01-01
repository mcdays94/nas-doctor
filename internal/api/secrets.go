package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/mcdays94/nas-doctor/internal"
	"github.com/mcdays94/nas-doctor/internal/scheduler"
	"github.com/mcdays94/nas-doctor/internal/storage"
)

// Stored secrets
//
// Settings holds credentials for other systems: the Proxmox and Kubernetes
// tokens, webhook addresses, request headers, the keys of other NAS Doctor
// instances. Settings is open to the whole network until sign-in is turned
// on, and it used to return all of them as stored.
//
// A stored secret is now never sent back, to anyone. A placeholder takes
// its place. When the placeholder comes back in a save or a connection
// test it means "the one you have", and the stored value is put back.
//
// A stored secret is also only ever used with the server it was saved for.
// Otherwise, on an open instance, anyone could point the Proxmox address at
// a machine of their own, press Test, and be sent the token they were not
// allowed to read. Changing the address means entering the secret again.
//
// The one exception to "never sent back" is NAS Doctor's own API key, which
// a request that already holds the key, or a session made from it, may read
// (Settings has a Copy button for it).

// storedMark starts every placeholder. It is plain letters and dashes so
// that it survives every form a secret is edited in: header lists split on
// ":", "=" and ",", and addresses.
const storedMark = "nd-stored-"

// secretKeyConfigKey is where the key that placeholders are derived from is
// kept, outside the settings document.
const secretKeyConfigKey = "secret_placeholder_key"

func isPlaceholder(v string) bool { return strings.Contains(v, storedMark) }

// secretRef is one secret in the settings.
type secretRef struct {
	label string  // how messages name it
	value *string // where it lives
	// dest is the server the secret is sent to.
	dest string
	// address marks a value that is itself an address, and a credential
	// because of its path: a webhook. Its placeholder keeps the server
	// name readable.
	address bool
}

// Destinations of secrets that are not sent to a server with the request
// they belong to. They keep a placeholder from being moved to a field of
// another kind.
const (
	destSelf    = "(this instance)"
	destAddress = "(an address)"
)

// eachSecret calls fn for every secret in st. It is the only list of what
// counts as a secret: hiding and restoring both go through it, so a field
// added here is covered by both.
func eachSecret(st *Settings, fn func(secretRef) error) error {
	if err := fn(secretRef{label: "the API key", value: &st.APIKey, dest: destSelf}); err != nil {
		return err
	}
	if err := fn(proxmoxSecret(&st.Proxmox.Secret, st.Proxmox.URL)); err != nil {
		return err
	}
	if err := fn(kubernetesSecret(&st.Kubernetes.Token, st.Kubernetes.URL)); err != nil {
		return err
	}
	for i := range st.Notifications.Webhooks {
		if err := eachWebhookSecret(&st.Notifications.Webhooks[i], fn); err != nil {
			return err
		}
	}
	for i := range st.LogPush.Destinations {
		d := &st.LogPush.Destinations[i]
		if err := eachHeader(d.Headers, fmt.Sprintf("log destination %q", d.Name), serverOf(d.URL), fn); err != nil {
			return err
		}
	}
	for i := range st.ServiceChecks.Checks {
		if err := eachCheckSecret(&st.ServiceChecks.Checks[i], fn); err != nil {
			return err
		}
	}
	for i := range st.Fleet {
		if err := eachServerSecret(&st.Fleet[i], fn); err != nil {
			return err
		}
	}
	return nil
}

func proxmoxSecret(value *string, addr string) secretRef {
	return secretRef{label: "the Proxmox token secret", value: value, dest: serverOf(addr)}
}

func kubernetesSecret(value *string, addr string) secretRef {
	return secretRef{label: "the Kubernetes token", value: value, dest: serverOf(addr)}
}

func eachWebhookSecret(wh *internal.WebhookConfig, fn func(secretRef) error) error {
	name := fmt.Sprintf("webhook %q", wh.Name)
	if err := fn(secretRef{label: "the address of " + name, value: &wh.URL, dest: destAddress, address: true}); err != nil {
		return err
	}
	// Read after fn, which may just have restored the address.
	dest := serverOf(wh.URL)
	if err := fn(secretRef{label: "the signing secret of " + name, value: &wh.Secret, dest: dest}); err != nil {
		return err
	}
	return eachHeader(wh.Headers, name, dest, fn)
}

func eachCheckSecret(c *internal.ServiceCheckConfig, fn func(secretRef) error) error {
	return eachHeader(c.Headers, fmt.Sprintf("service check %q", c.Name), serverOf(scheduler.NormalizeHTTPURL(c.Target)), fn)
}

func eachServerSecret(srv *internal.RemoteServer, fn func(secretRef) error) error {
	name := fmt.Sprintf("fleet server %q", srv.Name)
	dest := serverOf(srv.URL)
	if err := fn(secretRef{label: "the API key of " + name, value: &srv.APIKey, dest: dest}); err != nil {
		return err
	}
	return eachHeader(srv.Headers, name, dest, fn)
}

// eachHeader visits the values of a header map. Which headers carry a
// credential cannot be told from their names, so all of them count.
func eachHeader(headers map[string]string, owner, dest string, fn func(secretRef) error) error {
	for _, k := range slices.Sorted(maps.Keys(headers)) {
		v := headers[k]
		if err := fn(secretRef{label: fmt.Sprintf("the %s header of %s", k, owner), value: &v, dest: dest}); err != nil {
			return err
		}
		if v != headers[k] {
			headers[k] = v
		}
	}
	return nil
}

// serverOf names the server an address points at: host and port, with the
// scheme's usual port filled in.
func serverOf(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	full := addr
	if !strings.Contains(full, "://") {
		full = "//" + full
	}
	u, err := url.Parse(full)
	if err != nil || u.Hostname() == "" {
		return strings.ToLower(addr)
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// copySecrets returns st with its own copy of everything eachSecret can
// write to, so that hiding secrets never touches the original.
func copySecrets(st Settings) Settings {
	st.Notifications.Webhooks = slices.Clone(st.Notifications.Webhooks)
	for i := range st.Notifications.Webhooks {
		wh := &st.Notifications.Webhooks[i]
		wh.Headers = maps.Clone(wh.Headers)
	}
	st.LogPush.Destinations = slices.Clone(st.LogPush.Destinations)
	for i := range st.LogPush.Destinations {
		d := &st.LogPush.Destinations[i]
		d.Headers = maps.Clone(d.Headers)
	}
	st.ServiceChecks.Checks = slices.Clone(st.ServiceChecks.Checks)
	for i := range st.ServiceChecks.Checks {
		c := &st.ServiceChecks.Checks[i]
		c.Headers = maps.Clone(c.Headers)
	}
	st.Fleet = slices.Clone(st.Fleet)
	for i := range st.Fleet {
		srv := &st.Fleet[i]
		srv.Headers = maps.Clone(srv.Headers)
	}
	return st
}

// secretVault knows the secrets of one settings value and the placeholder
// each of them goes by.
type secretVault struct {
	key    func() []byte
	stored map[string]storedSecret
}

type storedSecret struct {
	value string
	dests map[string]bool // servers this value is saved for
}

// vaultFor indexes the secrets in st.
func (s *Server) vaultFor(st Settings) secretVault {
	v := secretVault{key: s.placeholderKey, stored: make(map[string]storedSecret)}
	_ = eachSecret(&st, func(ref secretRef) error { // this fn never fails
		if *ref.value == "" {
			return nil
		}
		p := v.placeholder(ref)
		e, ok := v.stored[p]
		if !ok {
			e = storedSecret{value: *ref.value, dests: make(map[string]bool)}
			v.stored[p] = e
		}
		e.dests[ref.dest] = true
		return nil
	})
	return v
}

// storedVault is vaultFor the settings as they are saved now.
func (s *Server) storedVault() (secretVault, error) {
	st, err := s.loadSettings()
	if err != nil {
		return secretVault{}, fmt.Errorf("settings unavailable: %w", err)
	}
	return s.vaultFor(st), nil
}

// placeholder returns what stands in for ref outside the server. It is a
// keyed digest, so it stays the same for as long as the secret does (an
// entry can be renamed or moved without losing its secret) and says nothing
// about the secret, not even one that could be guessed.
func (v secretVault) placeholder(ref secretRef) string {
	if *ref.value == "" {
		return ""
	}
	m := hmac.New(sha256.New, v.key())
	m.Write([]byte(*ref.value))
	p := storedMark + hex.EncodeToString(m.Sum(nil)[:8])
	if ref.address {
		if u, err := url.Parse(*ref.value); err == nil && u.Scheme != "" && u.Host != "" {
			return u.Scheme + "://" + u.Host + "/" + p
		}
	}
	return p
}

// hide replaces a secret with its placeholder.
func (v secretVault) hide(ref secretRef) error {
	*ref.value = v.placeholder(ref)
	return nil
}

// errStoredSecret is a placeholder that cannot be turned back into the
// secret it stands for. The message is for the person filling in the form.
type errStoredSecret struct{ msg string }

func (e errStoredSecret) Error() string { return e.msg }

// restore replaces a placeholder with the secret it stands for. Any other
// value is a new one and is left alone.
func (v secretVault) restore(ref secretRef) error {
	if !isPlaceholder(*ref.value) {
		return nil
	}
	e, ok := v.stored[*ref.value]
	if !ok {
		return errStoredSecret{ref.label + " was only partly changed, or was replaced after this page was loaded. Enter it again in full"}
	}
	if !e.dests[ref.dest] {
		return errStoredSecret{ref.label + " was saved for a different address, and is not sent anywhere else. Enter it again to use it here"}
	}
	*ref.value = e.value
	return nil
}

// hideSecrets returns st with every secret replaced by its placeholder.
func (v secretVault) hideSecrets(st Settings) Settings {
	st = copySecrets(st)
	_ = eachSecret(&st, v.hide) // hide never fails
	return st
}

// settingsForClient is st as it may leave the server. knowsKey says that
// whoever asked has shown that they hold the API key.
func (s *Server) settingsForClient(st Settings, knowsKey bool) Settings {
	out := s.vaultFor(st).hideSecrets(settingsForResponse(st))
	if knowsKey {
		out.APIKey = st.APIKey
	}
	return out
}

// fleetForClient is a server list as it may leave the server.
func (s *Server) fleetForClient(servers []internal.RemoteServer) []internal.RemoteServer {
	return s.vaultFor(Settings{}).hideSecrets(Settings{Fleet: servers}).Fleet
}

// writeSecretError answers a request whose placeholder could not be
// restored, or reports that the stored settings could not be read.
func writeSecretError(w http.ResponseWriter, err error) {
	var bad errStoredSecret
	if errors.As(err, &bad) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": bad.msg})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
}

// placeholderKey returns the key placeholders are derived from: random, made
// once per install, never sent anywhere. It is stored so that a Settings
// page left open across a restart can still be saved.
func (s *Server) placeholderKey() []byte {
	s.secretKeyOnce.Do(func() {
		keep := false
		if s.store != nil {
			raw, err := s.store.GetConfig(secretKeyConfigKey)
			if k, derr := hex.DecodeString(raw); err == nil && derr == nil && len(k) == sha256.Size {
				s.secretKey = k
				return
			}
			// Replace a missing or damaged key, but not one that merely
			// could not be read this time.
			keep = err == nil || errors.Is(err, storage.ErrConfigNotFound)
		}
		k := make([]byte, sha256.Size)
		_, _ = rand.Read(k) // never fails, see crypto/rand
		s.secretKey = k
		if keep {
			if err := s.store.SetConfig(secretKeyConfigKey, hex.EncodeToString(k)); err != nil && s.logger != nil {
				s.logger.Warn("could not store the placeholder key; open Settings pages will need a reload after a restart", "error", err)
			}
		}
	})
	return s.secretKey
}
