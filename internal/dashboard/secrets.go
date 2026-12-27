package dashboard

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/secretstore"
)

// StatusShellOnly is what a row shows for an env: reference: the dashboard
// does not see the shell the person starts stackfork from (design D4).
const StatusShellOnly = "shell only"

const shellOnlyNote = "the dashboard does not see your shell environment"

// SecretDialogAvailable reports whether this system has a native
// hidden-answer dialog; without one a row shows the command instead. A var
// so tests can answer it.
var SecretDialogAvailable = func() bool { return runtime.GOOS == "darwin" || runtime.GOOS == "windows" }

// AskSecretValue opens the dialog that asks a person for a value and returns
// what they typed. It names the repository, the secret and the item so a
// forged request cannot pass for anything else. A var so tests can answer it.
var AskSecretValue func(repo, name, item string) (string, error)

// secretsState holds the statuses a Check found, by reference, in memory only
// and for as long as the value cache (design D11, D14). A page load reads
// them; it never starts a store prompt.
type secretsState struct {
	mu     sync.Mutex
	known  map[string]knownRef
	exists map[string]knownRef // keychain existence checks, kept for existsTTL: a page poll must not run a tool every 3 s
	dialog sync.Mutex          // one value dialog at a time
	check  sync.Mutex          // one check at a time: two could ask 1Password for the same item
}

type knownRef struct {
	lifecycle.RefStatus
	at time.Time
}

func (s *secretsState) remember(ref string, st lifecycle.RefStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.known == nil {
		s.known = map[string]knownRef{}
	}
	s.known[ref] = knownRef{st, time.Now()}
}

func (s *secretsState) forget(ref string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.known, ref)
	delete(s.exists, ref)
}

const existsTTL = 30 * time.Second

func (s *secretsState) rememberExists(ref string, st lifecycle.RefStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exists == nil {
		s.exists = map[string]knownRef{}
	}
	s.exists[ref] = knownRef{st, time.Now()}
}

func (s *secretsState) snapshot() map[string]lifecycle.RefStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]lifecycle.RefStatus{}
	for ref, k := range s.known {
		if time.Since(k.at) > lifecycle.SecretCacheTTL {
			delete(s.known, ref)
			continue
		}
		out[ref] = k.RefStatus
	}
	for ref, k := range s.exists {
		if _, checked := out[ref]; checked {
			continue
		}
		if time.Since(k.at) > existsTTL {
			delete(s.exists, ref)
			continue
		}
		out[ref] = k.RefStatus
	}
	return out
}

// secretJSON is one row of /api/secrets: names, references and statuses,
// never a value.
type secretJSON struct {
	lifecycle.SecretRow
	CanSet bool `json:"can_set"`
}

type secretsResponse struct {
	Repo    string       `json:"repo"`
	Secrets []secretJSON `json:"secrets"`
}

// secretRows are the rows of a repository from what is known without a
// prompt. An env: reference is never evaluated: the dashboard's own
// environment is not the person's shell.
func (s *Server) secretRows(repo string) ([]secretJSON, error) {
	known := s.secrets.snapshot()
	rows, err := lifecycle.SecretRows(repo, repo, false, known, nil, s.NewStateBase, s.LegacyStateBase)
	if err != nil {
		return nil, err
	}
	out := make([]secretJSON, 0, len(rows))
	for _, r := range rows {
		if _, had := known[r.Reference]; !had && strings.HasPrefix(r.Reference, "keychain:") {
			s.secrets.rememberExists(r.Reference, lifecycle.RefStatus{Status: secretstore.Status(r.Status), Detail: r.Detail})
		}
		if strings.HasPrefix(r.Reference, "env:") {
			r.Status, r.Detail = StatusShellOnly, shellOnlyNote
		}
		out = append(out, secretJSON{SecretRow: r, CanSet: strings.HasPrefix(r.Reference, "keychain:") && SecretDialogAvailable()})
	}
	return out, nil
}

func writeSecrets(w http.ResponseWriter, repo string, rows []secretJSON) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(secretsResponse{Repo: repo, Secrets: rows}) //nolint:errcheck // client gone
}

func (s *Server) secretsAuthorized(w http.ResponseWriter, r *http.Request) bool {
	if !s.tokenValid(r) {
		http.Error(w, "missing or invalid token", http.StatusForbidden)
		return false
	}
	if !s.originAllowed(r.Header.Get("Origin")) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return false
	}
	return true
}

func (s *Server) secretsRepo(w http.ResponseWriter, path string) *repos.Repo {
	repo := s.scannedRepo(path)
	if path == "" || repo == nil {
		writeActionResult(w, http.StatusForbidden, actionResponse{Message: "not a repo found by the scan under a configured folder"})
		return nil
	}
	return repo
}

// handleSecrets is GET /api/secrets?repo=PATH: the rows, from what is
// already known. It starts no store prompt.
func (s *Server) handleSecrets(w http.ResponseWriter, r *http.Request) {
	repo := s.secretsRepo(w, r.URL.Query().Get("repo"))
	if repo == nil {
		return
	}
	rows, err := s.secretRows(repo.Path)
	if err != nil {
		writeActionResult(w, http.StatusInternalServerError, actionResponse{Message: err.Error()})
		return
	}
	writeSecrets(w, repo.Path, rows)
}

type secretsRequest struct {
	Repo string `json:"repo"`
	Name string `json:"name,omitempty"`
	All  bool   `json:"all,omitempty"` // of a check: every reference of this machine
}

func decodeSecretsRequest(w http.ResponseWriter, r *http.Request) (secretsRequest, bool) {
	var req secretsRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return req, false
	}
	return req, true
}

// checkRef reads one reference in full, and remembers only how that went.
func (s *Server) checkRef(ref string) lifecycle.RefStatus {
	_, st, err := compose.CheckSecret(ref)
	out := lifecycle.RefStatus{Status: st}
	if err != nil && st != secretstore.Resolves {
		out.Detail, _, _ = strings.Cut(err.Error(), "\n")
	}
	s.secrets.remember(ref, out)
	return out
}

// checkMapped is the check of everything that this machine maps, for Settings.
func (s *Server) checkMapped(w http.ResponseWriter) {
	cfg, err := config.Load()
	if err != nil {
		writeActionResult(w, http.StatusInternalServerError, actionResponse{Message: err.Error()})
		return
	}
	read, rows := map[string]lifecycle.RefStatus{}, []secretJSON{}
	for _, m := range mappedSecrets(cfg) {
		row := m.secretJSON
		if strings.HasPrefix(m.Reference, "env:") {
			row.Status, row.Detail = StatusShellOnly, shellOnlyNote
		} else {
			st, had := read[m.Reference]
			if !had {
				st = s.checkRef(m.Reference)
				read[m.Reference] = st
			}
			row.Status, row.Detail = string(st.Status), st.Detail
		}
		rows = append(rows, row)
	}
	writeSecrets(w, "", rows)
}

// handleSecretsCheck is POST /api/secrets/check {repo} or {all}: the one place a
// page load's worth of references is read in full (a 1Password prompt is
// possible), on a person's click. It checks every instance of the repository,
// which also remembers their values for the log view's redaction (D11).
func (s *Server) handleSecretsCheck(w http.ResponseWriter, r *http.Request) {
	if !s.secretsAuthorized(w, r) {
		return
	}
	req, ok := decodeSecretsRequest(w, r)
	if !ok {
		return
	}
	var repo *repos.Repo
	if !req.All {
		if repo = s.secretsRepo(w, req.Repo); repo == nil {
			return
		}
	}
	if !s.secrets.check.TryLock() {
		writeActionResult(w, http.StatusConflict, actionResponse{Message: "a check is already running"})
		return
	}
	defer s.secrets.check.Unlock()
	if req.All {
		s.checkMapped(w)
		return
	}

	seen := map[string]bool{}
	for _, wt := range repo.Worktrees {
		if wt.Instance == nil {
			continue
		}
		dir, _, _, info, err := s.resolveInstance(wt.Instance.Project)
		if err != nil {
			continue
		}
		if _, statuses, err := lifecycle.CheckSecretsStatus(dir, info); err == nil {
			for ref, st := range statuses {
				s.secrets.remember(ref, st)
				seen[ref] = true
			}
		}
	}
	rows, err := s.secretRows(repo.Path)
	if err != nil {
		writeActionResult(w, http.StatusInternalServerError, actionResponse{Message: err.Error()})
		return
	}
	for _, row := range rows { // references no instance carries
		ref := row.Reference
		if ref == "" || seen[ref] || strings.HasPrefix(ref, "env:") {
			continue
		}
		seen[ref] = true
		s.checkRef(ref)
	}
	if rows, err = s.secretRows(repo.Path); err != nil {
		writeActionResult(w, http.StatusInternalServerError, actionResponse{Message: err.Error()})
		return
	}
	writeSecrets(w, repo.Path, rows)
}

// handleSecretsSet is POST /api/secrets/set {repo, name}: a native dialog
// asks the person for the value and the server writes it to the store. The
// value never travels over HTTP, in either direction (D3, D14).
func (s *Server) handleSecretsSet(w http.ResponseWriter, r *http.Request) {
	if !s.secretsAuthorized(w, r) {
		return
	}
	req, ok := decodeSecretsRequest(w, r)
	if !ok {
		return
	}
	label, ref, ok := s.secretTarget(w, req)
	if !ok {
		return
	}
	kind, item, perr := secretstore.ParseRef(ref)
	if perr != nil || kind != secretstore.KindKeychain {
		writeActionResult(w, http.StatusBadRequest, actionResponse{Message: "only a keychain: reference takes a value here; map the name to one with stackfork secret map"})
		return
	}
	if !SecretDialogAvailable() {
		writeActionResult(w, http.StatusNotImplemented, actionResponse{Message: "this system has no value dialog; run printenv VAR | stackfork secret set " + item})
		return
	}
	if !s.secrets.dialog.TryLock() {
		writeActionResult(w, http.StatusConflict, actionResponse{Message: "a value dialog is already open"})
		return
	}
	defer s.secrets.dialog.Unlock()

	value, err := AskSecretValue(label, req.Name, item)
	if err != nil {
		writeActionResult(w, http.StatusOK, actionResponse{Message: "nothing stored: " + scrub(err.Error(), value)})
		return
	}
	if err := secretstore.Store(item, value); err != nil {
		writeActionResult(w, http.StatusOK, actionResponse{Message: "nothing stored: " + scrub(err.Error(), value)})
		return
	}
	s.secrets.forget(ref)
	writeActionResult(w, http.StatusOK, actionResponse{OK: true, Message: "stored keychain:" + item})
}

// secretTarget finds the reference a Set value names: a name of a repository
// the scan found (declared, mapped or inherited), or a name mapped on a
// folder or repository key the config holds. It writes the refusal itself.
func (s *Server) secretTarget(w http.ResponseWriter, req secretsRequest) (label, ref string, ok bool) {
	refs := map[string]string{}
	if repo := s.scannedRepo(req.Repo); repo != nil {
		rows, err := s.secretRows(repo.Path)
		if err != nil {
			writeActionResult(w, http.StatusInternalServerError, actionResponse{Message: err.Error()})
			return
		}
		label = repo.Name
		for _, row := range rows {
			refs[row.Name] = row.Reference
		}
	} else if cfg, err := config.Load(); err == nil && req.Repo != "" && len(cfg.SecretsFor(req.Repo)) > 0 {
		label, refs = filepath.Base(req.Repo), cfg.SecretsFor(req.Repo)
	} else {
		writeActionResult(w, http.StatusForbidden, actionResponse{Message: "not a repo found by the scan under a configured folder"})
		return
	}
	if ref, ok = refs[req.Name]; !ok {
		writeActionResult(w, http.StatusNotFound, actionResponse{Message: "not a declared or mapped secret of this repo"})
	}
	return
}

// secretMapRequest is the body of the map and unmap endpoints. Scope is
// "repo" (a repository the scan found) or "folder" (any folder config.Map
// accepts). Reference is a reference, never a value: the one to map, or the one
// that a person saw before Unmap. NewItem maps the name to a keychain item that
// it alone has, and then the server names it.
type secretMapRequest struct {
	Scope     string `json:"scope"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Reference string `json:"reference"`
	NewItem   bool   `json:"new_item"`
}

type secretMapResponse struct {
	OK        bool   `json:"ok"`
	Message   string `json:"message"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Reference string `json:"reference"`
	// Missing: a keychain: item that has no value yet. CanSet: this system can
	// ask for it in a native dialog. Together they make the page offer Set value.
	Missing bool `json:"missing"`
	CanSet  bool `json:"can_set"`
}

func decodeSecretMapRequest(w http.ResponseWriter, r *http.Request) (secretMapRequest, bool) {
	var req secretMapRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return req, false
	}
	if strings.HasPrefix(req.Path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			req.Path = filepath.Join(home, req.Path[2:])
		}
	}
	return req, true
}

// newItem is a reference to an item of the keychain that only one secret has: the one that it
// has by now, or a name that no other mapping and no item uses. The name has the folder and the
// secret, and a random end when somebody has that one. When the keychain does not say if it has
// an item there is no name: two repositories with one name never share a value unless somebody
// says so.
func newItem(cfg *config.Config, path, name string) (string, error) {
	others := map[string]bool{}
	for p, names := range cfg.Secrets {
		for n, ref := range names {
			others[ref] = others[ref] || p != path || n != name
		}
	}
	first := "keychain:" + itemName(filepath.Base(path), name)
	if end, own := strings.CutPrefix(cfg.Secrets[path][name], first); own && itemEnd.MatchString(end) && !others[first+end] {
		return first + end, nil
	}
	ref := first
	for range 5 {
		st := secretstore.Resolves // somebody has it
		if !others[ref] {
			st = secretstore.Exists(ref)
		}
		switch st {
		case secretstore.Missing:
			return ref, nil
		case secretstore.Resolves:
			ref = fmt.Sprintf("%s-%06x", first, rand.IntN(1<<24))
		default:
			return "", fmt.Errorf("the keychain does not say if it has %s already (%s), so nothing was mapped. Try again, or give a reference", strings.TrimPrefix(ref, "keychain:"), st)
		}
	}
	return "", errors.New("the keychain says that it has every new item, so nothing was mapped. Give a reference")
}

var (
	itemEnd   = regexp.MustCompile(`^(-[0-9a-f]{6})?$`)
	notInItem = regexp.MustCompile(`[^a-z0-9]+`)
)

// itemName has the letters and digits of its parts, 48 of each at most.
func itemName(parts ...string) string {
	var out []string
	for _, p := range parts {
		p = strings.Trim(notInItem.ReplaceAllString(strings.ToLower(p), "-"), "-")
		if p = strings.TrimRight(p[:min(len(p), 48)], "-"); p != "" {
			out = append(out, p)
		}
	}
	return cmp.Or(strings.Join(out, "-"), "secret")
}

// handleSecretsMap is POST /api/secrets/map: the dashboard's map command. It
// takes a reference and never a value; config.Map refuses anything else
// without echoing it.
func (s *Server) handleSecretsMap(w http.ResponseWriter, r *http.Request) {
	if !s.secretsAuthorized(w, r) {
		return
	}
	req, ok := decodeSecretMapRequest(w, r)
	if !ok {
		return
	}
	switch req.Scope {
	case "repo":
		if s.scannedRepo(req.Path) == nil {
			writeActionResult(w, http.StatusForbidden, actionResponse{Message: "not a repo found by the scan under a configured folder"})
			return
		}
	case "folder":
		if !filepath.IsAbs(req.Path) {
			writeActionResult(w, http.StatusBadRequest, actionResponse{Message: "enter the full path of a folder, such as ~/clients/acme"})
			return
		}
	default:
		writeActionResult(w, http.StatusBadRequest, actionResponse{Message: "scope must be repo or folder"})
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	cfg, err := config.Load()
	if err == nil && req.NewItem {
		var at string
		if at, err = identity.ResolvePath(req.Path); err == nil {
			req.Reference, err = newItem(cfg, at, req.Name)
		}
	}
	if err == nil {
		if err = cfg.Map(req.Path, req.Name, req.Reference); err == nil {
			err = cfg.Save()
		}
	}
	if err != nil {
		writeActionResult(w, http.StatusBadRequest, actionResponse{Message: err.Error()})
		return
	}
	s.secrets.forget(req.Reference)
	resp := secretMapResponse{OK: true, Message: "mapped " + req.Name, Path: req.Path, Name: req.Name, Reference: req.Reference}
	if strings.HasPrefix(req.Reference, "keychain:") {
		resp.Missing = secretstore.Exists(req.Reference) == secretstore.Missing
		resp.CanSet = SecretDialogAvailable()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp) //nolint:errcheck // client gone
}

// handleSecretsUnmap is POST /api/secrets/unmap {path, name, reference}: the
// dashboard's unmap command. It removes a map entry only; a stored value stays
// where it is. When the name points to another reference by now, nobody agreed to
// remove that one.
func (s *Server) handleSecretsUnmap(w http.ResponseWriter, r *http.Request) {
	if !s.secretsAuthorized(w, r) {
		return
	}
	req, ok := decodeSecretMapRequest(w, r)
	if !ok {
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	cfg, err := config.Load()
	if err == nil {
		at, _ := identity.ResolvePath(req.Path)
		if now := cfg.Secrets[at][req.Name]; now != "" && now != req.Reference {
			writeActionResult(w, http.StatusConflict, actionResponse{Message: req.Name + " points to something else by now. Close this and look at it again"})
			return
		}
		if err = cfg.Unmap(req.Path, req.Name); err != nil {
			writeActionResult(w, http.StatusNotFound, actionResponse{Message: err.Error()})
			return
		}
		err = cfg.Save()
	}
	if err != nil {
		writeActionResult(w, http.StatusInternalServerError, actionResponse{Message: err.Error()})
		return
	}
	writeActionResult(w, http.StatusOK, actionResponse{OK: true, Message: "unmapped " + req.Name})
}

// scrub removes a value from a message that should never have held it.
func scrub(msg, value string) string {
	if value != "" {
		msg = strings.ReplaceAll(msg, value, "…")
	}
	line, _, _ := strings.Cut(msg, "\n")
	return line
}

// secretView is a secret on a page: one that a repository needs, in its Configuration, or one
// that this machine maps, in Settings. It never has the value.
type secretView struct {
	secretJSON
	Key         string // of its controls
	Note        string // what it is for, or who uses it
	Chip        chipView
	Repo        string // the repository or the folder that a new reference is for
	App, Folder string // the name of that repository and where it is, in Configuration
	At          string // what maps it on this machine: the repository, a folder over it, or ""
}

// Origin says where its reference comes from.
func (v secretView) Origin() string {
	if v.From != "" {
		return v.Source + ": " + v.From
	}
	return v.Source
}

// NoValue says that its item is not in the keychain yet, and that this system can ask for it.
func (v secretView) NoValue() bool {
	return v.CanSet && v.Status == string(secretstore.Missing)
}

// SetCmd and MapCmd do it in a terminal.
func (v secretView) SetCmd() string {
	if item, ok := strings.CutPrefix(v.Reference, "keychain:"); ok {
		return "printenv VAR | stackfork secret set " + item
	}
	return ""
}

func (v secretView) MapCmd() string {
	return "stackfork secret map " + shq(cmp.Or(v.At, v.Repo)) + " " + shq(v.Name+"="+cmp.Or(v.Reference, "REF"))
}

// Where is who uses the mapping, for a person.
func (v secretView) Where() string { return mappedFor(v.At) }

// mappedFor is a repository, or every one in a folder. Two repositories can have one name, so
// it has the path.
func mappedFor(path string) string {
	if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
		return "Every repository in " + tildePath(path)
	}
	return tildePath(path)
}

// secretChip is the StatusChip of a row: glyph and word, never colour alone.
func secretChip(r secretJSON) chipView {
	detail := r.Detail
	switch {
	case r.Status == StatusShellOnly:
		return chipView{Class: "off", Glyph: glyphOff, Label: "Shell only", Title: shellOnlyNote}
	case r.Reference == "":
		return chipView{Class: "failed", Glyph: glyphFailed, Label: "Missing", Title: "no reference on this machine; map it with stackfork secret map"}
	}
	switch secretstore.Status(r.Status) {
	case secretstore.Resolves:
		return chipView{Class: "ok", Glyph: glyphOK, Label: "Resolves"}
	case secretstore.Missing:
		return chipView{Class: "failed", Glyph: glyphFailed, Label: "Missing", Title: detail}
	case secretstore.Locked:
		return chipView{Class: "attention", Glyph: glyphAttention, Label: "Locked", Title: detail}
	case secretstore.NotChecked:
		return chipView{Class: "off", Glyph: glyphOff, Label: "Not checked", Title: "Check reads it; 1Password may ask you to unlock it"}
	case secretstore.Unavailable:
		return chipView{Class: "attention", Glyph: glyphAttention, Label: "Unavailable", Title: detail}
	}
	return chipView{Class: "failed", Glyph: glyphFailed, Label: "Error", Title: detail}
}

// repoSecrets are the rows of the secrets of a repository. It starts no store
// prompt.
func (s *Server) repoSecrets(repo repos.Repo) []secretView {
	rows, err := s.secretRows(repo.Path)
	if err != nil {
		return nil
	}
	out := make([]secretView, 0, len(rows))
	for _, r := range rows {
		v := secretView{secretJSON: r, Key: "rp/" + repo.Path + "/secret/" + r.Name, Note: r.Hint, Chip: secretChip(r),
			Repo: repo.Path, App: repo.Name, Folder: tildePath(filepath.Dir(repo.Path))}
		switch r.Source {
		case lifecycle.SourceMap:
			v.At = repo.Path
		case lifecycle.SourceFolder:
			v.At = r.From
		}
		out = append(out, v)
	}
	return out
}

// hasSecrets says that a Start of the repository has a secret to resolve.
func (s *Server) hasSecrets(repo string) bool {
	rows, err := s.secretRows(repo)
	return err == nil && len(rows) > 0
}

// mappedSecrets are the entries of the map of this machine, for a repository or for every
// repository in a folder. It reads none of them.
func mappedSecrets(cfg *config.Config) []secretView {
	paths := make([]string, 0, len(cfg.Secrets))
	for p := range cfg.Secrets {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var out []secretView
	for _, p := range paths {
		names := make([]string, 0, len(cfg.Secrets[p]))
		for n := range cfg.Secrets[p] {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			ref := cfg.Secrets[p][n]
			out = append(out, secretView{secretJSON: secretJSON{SecretRow: lifecycle.SecretRow{Name: n, Reference: ref}, CanSet: strings.HasPrefix(ref, "keychain:") && SecretDialogAvailable()},
				Key: "settings/secret/" + p + "/" + n, Note: mappedFor(p), Repo: p, At: p})
		}
	}
	return out
}

// secretMappings are the rows of Settings. A status never needs a prompt: the same existence
// check as a row of a repository.
func (s *Server) secretMappings(cfg *config.Config) []secretView {
	known, out := s.secrets.snapshot(), mappedSecrets(cfg)
	for i := range out {
		row := &out[i]
		if ref := row.Reference; strings.HasPrefix(ref, "env:") {
			row.Status, row.Detail = StatusShellOnly, shellOnlyNote
		} else {
			st, had := known[ref]
			if !had {
				var err error
				if st.Status, err = compose.ExistsSecret(ref); err != nil && st.Status != secretstore.Resolves {
					st.Detail, _, _ = strings.Cut(err.Error(), "\n")
				}
				known[ref] = st
				if strings.HasPrefix(ref, "keychain:") {
					s.secrets.rememberExists(ref, st)
				}
			}
			row.Status, row.Detail = string(st.Status), st.Detail
		}
		row.Chip = secretChip(row.secretJSON)
	}
	return out
}
