package ycommon

import (
	"sort"
	"strings"
	"sync"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

// ModerationService is the runtime service name shared by assistant blockOne
// and groupAdmin whitelist/vote/verify logic.
const ModerationService = "yenai.moderation"

// ModerationStore holds white/black lists for users and groups plus the
// white-list auto-unban switch. Until a list is modified through the store it
// is derived live from the plugin config (whiteQQ/blackQQ/whiteGroup/blackGroup),
// so a config that arrives after module registration is still honoured.
// Mutations are in-memory only and reset on restart.
type ModerationStore struct {
	cfg *Cfg

	mu      sync.RWMutex
	touched map[string]bool
	sets    map[string]map[string]bool

	noBanTouched bool
	noBan        bool
}

// NewModerationStore builds a store from cfg.
func NewModerationStore(cfg *Cfg) *ModerationStore {
	return &ModerationStore{
		cfg:     cfg,
		touched: map[string]bool{},
		sets:    map[string]map[string]bool{},
	}
}

// EnsureModeration returns the runtime moderation service, creating it if the
// assistant or group-admin module has not registered it yet.
func EnsureModeration(rt *ykit.Runtime) *ModerationStore {
	if rt == nil {
		return NewModerationStore(NewCfg(nil))
	}
	if v, ok := rt.Service(ModerationService).(*ModerationStore); ok && v != nil {
		return v
	}
	s := NewModerationStore(NewCfg(rt))
	rt.SetService(ModerationService, s)
	return s
}

// NormalizeModerationKind maps aliases to whiteQQ/blackQQ/whiteGroup/blackGroup.
func NormalizeModerationKind(kind string) (string, bool) {
	switch normKey(kind) {
	case "whiteqq", "whiteuser", "white":
		return "whiteQQ", true
	case "blackqq", "blackuser", "black":
		return "blackQQ", true
	case "whitegroup", "whitegroupchat", "whitegroupchats":
		return "whiteGroup", true
	case "blackgroup", "blackgroupchat", "blackgroupchats":
		return "blackGroup", true
	}
	return "", false
}

func moderationConfigKey(kind string) string {
	switch kind {
	case "whiteQQ":
		return "whiteQQ"
	case "blackQQ":
		return "blackQQ"
	case "whiteGroup":
		return "whiteGroup"
	case "blackGroup":
		return "blackGroup"
	}
	return kind
}

func normalizeID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.Trim(id, `"'`)
	return id
}

func (s *ModerationStore) configList(kind string) map[string]bool {
	out := map[string]bool{}
	if s == nil || s.cfg == nil {
		return out
	}
	for _, v := range s.cfg.StringList(moderationConfigKey(kind)) {
		if v = normalizeID(v); v != "" {
			out[v] = true
		}
	}
	return out
}

func (s *ModerationStore) currentLocked(kind string) map[string]bool {
	if s.touched[kind] {
		if s.sets[kind] == nil {
			s.sets[kind] = map[string]bool{}
		}
		return s.sets[kind]
	}
	set := s.configList(kind)
	s.sets[kind] = set
	return set
}

// Has reports whether id is in the given list.
func (s *ModerationStore) Has(kind, id string) bool {
	if s == nil {
		return false
	}
	k, ok := NormalizeModerationKind(kind)
	if !ok {
		return false
	}
	id = normalizeID(id)
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.touched[k] {
		return s.sets[k][id]
	}
	return s.configList(k)[id]
}

// Add inserts id into the list. already is true when it was already present.
func (s *ModerationStore) Add(kind, id string) (added bool, already bool) {
	if s == nil {
		return false, false
	}
	k, ok := NormalizeModerationKind(kind)
	if !ok {
		return false, false
	}
	id = normalizeID(id)
	if id == "" {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	set := s.currentLocked(k)
	if set[id] {
		s.touched[k] = true
		return false, true
	}
	set[id] = true
	s.touched[k] = true
	return true, false
}

// Delete removes id from the list. existed is false when it was absent.
func (s *ModerationStore) Delete(kind, id string) (deleted bool, existed bool) {
	if s == nil {
		return false, false
	}
	k, ok := NormalizeModerationKind(kind)
	if !ok {
		return false, false
	}
	id = normalizeID(id)
	if id == "" {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	set := s.currentLocked(k)
	if !set[id] {
		s.touched[k] = true
		return false, false
	}
	delete(set, id)
	s.touched[k] = true
	return true, true
}

// List returns a sorted snapshot of the list values.
func (s *ModerationStore) List(kind string) []string {
	if s == nil {
		return nil
	}
	k, ok := NormalizeModerationKind(kind)
	if !ok {
		return nil
	}
	s.mu.Lock()
	var set map[string]bool
	if s.touched[k] {
		set = s.sets[k]
	} else {
		set = s.configList(k)
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	s.mu.Unlock()
	sort.Strings(out)
	return out
}

// WhiteQQ / BlackQQ / WhiteGroup / BlackGroup convenience checks.
func (s *ModerationStore) WhiteQQ(id string) bool    { return s.Has("whiteQQ", id) }
func (s *ModerationStore) BlackQQ(id string) bool    { return s.Has("blackQQ", id) }
func (s *ModerationStore) WhiteGroup(id string) bool { return s.Has("whiteGroup", id) }
func (s *ModerationStore) BlackGroup(id string) bool { return s.Has("blackGroup", id) }

// Convenience add/delete wrappers around Add/Delete.
func (s *ModerationStore) AddWhiteQQ(id string) (bool, bool)    { return s.Add("whiteQQ", id) }
func (s *ModerationStore) DeleteWhiteQQ(id string) (bool, bool) { return s.Delete("whiteQQ", id) }
func (s *ModerationStore) AddBlackQQ(id string) (bool, bool)    { return s.Add("blackQQ", id) }
func (s *ModerationStore) DeleteBlackQQ(id string) (bool, bool) { return s.Delete("blackQQ", id) }
func (s *ModerationStore) AddWhiteGroup(id string) (bool, bool) {
	return s.Add("whiteGroup", id)
}
func (s *ModerationStore) DeleteWhiteGroup(id string) (bool, bool) {
	return s.Delete("whiteGroup", id)
}
func (s *ModerationStore) AddBlackGroup(id string) (bool, bool) {
	return s.Add("blackGroup", id)
}
func (s *ModerationStore) DeleteBlackGroup(id string) (bool, bool) {
	return s.Delete("blackGroup", id)
}

// NoBan returns the white-list auto-unban switch.
func (s *ModerationStore) NoBan() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	if s.noBanTouched {
		v := s.noBan
		s.mu.RUnlock()
		return v
	}
	s.mu.RUnlock()
	if s.cfg == nil {
		return false
	}
	return s.cfg.BoolOr(false, "noBan")
}

// SetNoBan updates the auto-unban switch in memory and config overrides.
func (s *ModerationStore) SetNoBan(v bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.noBanTouched = true
	s.noBan = v
	s.mu.Unlock()
	if s.cfg != nil {
		s.cfg.Set(v, "noBan")
	}
}

// Cfg exposes the bound config (used by modules sharing the store).
func (s *ModerationStore) Cfg() *Cfg {
	if s == nil {
		return nil
	}
	return s.cfg
}
