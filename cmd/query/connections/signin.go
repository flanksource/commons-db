package connections

import (
	"encoding/json"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/connection/plugin"
)

// signInUnsupported is the state of a connection that uses no login a person
// makes: a stored one, or a plugin's that does not declare the capability.
const signInUnsupported plugin.SignInState = "unsupported"

// signInHandler serves {prefix}/connections/signin:
//
//	GET  ?ref=       whether the login the connection uses works
//	POST {"ref"}     starts a login, finished in a browser at the URL answered
//	GET  /{id}?ref=  how a started login is going
func (s *Service) signInHandler(prefix string, next http.Handler) http.Handler {
	base := prefix + "/connections/signin"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, polled := strings.CutPrefix(r.URL.Path, base+"/")
		if r.URL.Path != base && !polled {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		switch {
		case r.Method == http.MethodGet && polled:
			s.pollSignIn(w, r, id)
		case r.Method == http.MethodGet:
			s.signInStatus(w, r)
		case r.Method == http.MethodPost && !polled:
			s.startSignIn(w, r)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}

func (s *Service) signInStatus(w http.ResponseWriter, r *http.Request) {
	reference, owned := s.plugins.Owns(r.URL.Query().Get("ref"))
	if !owned {
		writeJSON(w, plugin.SignInStatus{State: signInUnsupported})
		return
	}
	info, err := s.plugins.Info(r.Context(), reference.Type)
	if err != nil {
		writeSignInError(w, err)
		return
	}
	if !slices.Contains(info.Capabilities, plugin.CapabilitySignIn) {
		writeJSON(w, plugin.SignInStatus{State: signInUnsupported})
		return
	}
	status, err := s.plugins.SignInStatus(r.Context(), reference)
	if err != nil {
		writeSignInError(w, err)
		return
	}
	writeJSON(w, status)
}

func (s *Service) startSignIn(w http.ResponseWriter, r *http.Request) {
	host := (&url.URL{Host: r.Host}).Hostname()
	if host == "" || !slices.ContainsFunc(s.signInHosts, func(allowed string) bool {
		return strings.EqualFold(host, allowed)
	}) {
		http.Error(w, "host not allowed for sign-in", http.StatusForbidden)
		return
	}
	// A page of another site can only send JSON with this server's consent.
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		http.Error(w, "a sign-in is started with a JSON body", http.StatusUnsupportedMediaType)
		return
	}
	var body plugin.ReferenceRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "decode the sign-in request: "+err.Error(), http.StatusBadRequest)
		return
	}
	reference, owned := s.plugins.Owns(body.Ref)
	if !owned {
		http.Error(w, "the connection does not use a login", http.StatusNotFound)
		return
	}
	// The login comes back to the machine the plugin is on.
	if !fromThisMachine(r) {
		message := "sign in on the machine this server runs on: a login can only come back to it"
		if status, err := s.plugins.SignInStatus(r.Context(), reference); err == nil && status.Command != "" {
			message += "; run there: " + status.Command
		}
		http.Error(w, message, http.StatusConflict)
		return
	}
	started, err := s.plugins.StartSignIn(r.Context(), reference)
	if err != nil {
		writeSignInError(w, err)
		return
	}
	writeJSON(w, started)
}

func (s *Service) pollSignIn(w http.ResponseWriter, r *http.Request, id string) {
	reference, owned := s.plugins.Owns(r.URL.Query().Get("ref"))
	if !owned {
		http.Error(w, "the connection does not use a login", http.StatusNotFound)
		return
	}
	status, err := s.plugins.PollSignIn(r.Context(), reference, id)
	if err != nil {
		writeSignInError(w, err)
		return
	}
	writeJSON(w, status)
}

func writeSignInError(w http.ResponseWriter, err error) {
	code := http.StatusBadGateway
	switch plugin.ReasonOf(err) {
	case plugin.ReasonNotFound:
		code = http.StatusNotFound
	case plugin.ReasonUnsupported:
		code = http.StatusNotImplemented
	}
	http.Error(w, err.Error(), code)
}

// fromThisMachine reports whether the browser is on this machine. One behind a
// tunnel looks as if it is, and its login then fails to come back.
func fromThisMachine(r *http.Request) bool {
	if len(r.Header.Values("Forwarded")) > 0 {
		return false
	}
	clients := []string{r.RemoteAddr}
	for _, forwarded := range r.Header.Values("X-Forwarded-For") {
		clients = append(clients, strings.Split(forwarded, ",")...)
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	return !slices.ContainsFunc(clients, func(client string) bool {
		client = strings.TrimSpace(client)
		if host, _, err := net.SplitHostPort(client); err == nil {
			client = host
		}
		ip, err := netip.ParseAddr(client)
		if err != nil {
			return true
		}
		ip = ip.Unmap().WithZone("")
		return !ip.IsLoopback() && !slices.ContainsFunc(addresses, func(address net.Addr) bool {
			own, err := netip.ParsePrefix(address.String())
			return err == nil && own.Addr().Unmap().WithZone("") == ip
		})
	})
}
