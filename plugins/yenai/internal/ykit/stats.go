package ykit

import (
	"sync"
	"time"
)

// BotCounters tracks message counters for one bot id.
type BotCounters struct {
	Recv       uint64
	Sent       uint64
	Screenshot uint64
}

// UserCounters tracks received messages and handled hits for one user.
type UserCounters struct {
	Recv uint64
	Hit  uint64
}

// GroupCounters tracks received messages, handled hits and observed members
// for one group.
type GroupCounters struct {
	Recv    uint64
	Hit     uint64
	Members map[string]struct{}
}

// StatsSnapshot is an immutable copy of the runtime counters.
type StatsSnapshot struct {
	Started      time.Time
	Recv         uint64
	Sent         uint64
	Screenshot   uint64
	UniqueUsers  int
	UniqueGroups int
	Users        map[string]UserCounters
	Groups       map[string]GroupSnapshot
	Bots         map[string]BotCounters
}

// GroupSnapshot is the copied group state inside StatsSnapshot.
type GroupSnapshot struct {
	Recv        uint64
	Hit         uint64
	MemberCount int
}

// Stats is a concurrency-safe set of runtime counters used by the status
// panel (message counts) and by feature modules for lightweight diagnostics.
type Stats struct {
	mu        sync.Mutex
	started   time.Time
	recv      uint64
	sent      uint64
	shots     uint64
	users     map[string]*UserCounters
	groups    map[string]*GroupCounters
	bots      map[string]*BotCounters
	privUsers map[string]map[string]struct{}
}

// NewStats creates a zeroed Stats collector.
func NewStats() *Stats {
	return &Stats{
		started:   time.Now(),
		users:     map[string]*UserCounters{},
		groups:    map[string]*GroupCounters{},
		bots:      map[string]*BotCounters{},
		privUsers: map[string]map[string]struct{}{},
	}
}

// IncRecv records one received event. Message events increment the message
// counters; all events with a user/group update observed users/groups.
func (s *Stats) IncRecv(e *Event) {
	if s == nil || e == nil {
		return
	}
	uid := e.UserID
	if uid == "" {
		uid = e.Sender.UserID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bc := s.botLocked(e.BotID)
	if e.IsMessage() {
		s.recv++
		bc.Recv++
		if uid != "" {
			uc := s.userLocked(uid)
			uc.Recv++
		}
		if e.IsGroup() && e.GroupID != "" {
			gc := s.groupLocked(e.GroupID)
			gc.Recv++
			if uid != "" {
				gc.Members[uid] = struct{}{}
			}
		} else if uid != "" && e.BotID != "" {
			u := s.privUsers[e.BotID]
			if u == nil {
				u = map[string]struct{}{}
				s.privUsers[e.BotID] = u
			}
			u[uid] = struct{}{}
		}
	}
}

// IncSent records one successfully sent message (host.reply / host.send).
func (s *Stats) IncSent(botID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.sent++
	s.botLocked(botID).Sent++
	s.mu.Unlock()
}

// IncScreenshot records one rendered status/monitor screenshot.
func (s *Stats) IncScreenshot(botID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.shots++
	s.botLocked(botID).Screenshot++
	s.mu.Unlock()
}

// IncHit records a handled (claimed) event hit for its user and group.
func (s *Stats) IncHit(e *Event) {
	if s == nil || e == nil {
		return
	}
	uid := e.UserID
	if uid == "" {
		uid = e.Sender.UserID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if uid != "" {
		s.userLocked(uid).Hit++
	}
	if e.IsGroup() && e.GroupID != "" {
		s.groupLocked(e.GroupID).Hit++
	}
}

func (s *Stats) botLocked(botID string) *BotCounters {
	bc := s.bots[botID]
	if bc == nil {
		bc = &BotCounters{}
		s.bots[botID] = bc
	}
	return bc
}

func (s *Stats) userLocked(uid string) *UserCounters {
	uc := s.users[uid]
	if uc == nil {
		uc = &UserCounters{}
		s.users[uid] = uc
	}
	return uc
}

func (s *Stats) groupLocked(gid string) *GroupCounters {
	gc := s.groups[gid]
	if gc == nil {
		gc = &GroupCounters{Members: map[string]struct{}{}}
		s.groups[gid] = gc
	}
	return gc
}

// Snapshot returns a deep copy of the current counters.
func (s *Stats) Snapshot() StatsSnapshot {
	out := StatsSnapshot{}
	if s == nil {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out.Started = s.started
	out.Recv = s.recv
	out.Sent = s.sent
	out.Screenshot = s.shots
	out.UniqueUsers = len(s.users)
	out.UniqueGroups = len(s.groups)
	out.Users = make(map[string]UserCounters, len(s.users))
	for k, v := range s.users {
		out.Users[k] = *v
	}
	out.Groups = make(map[string]GroupSnapshot, len(s.groups))
	for k, v := range s.groups {
		out.Groups[k] = GroupSnapshot{Recv: v.Recv, Hit: v.Hit, MemberCount: len(v.Members)}
	}
	out.Bots = make(map[string]BotCounters, len(s.bots))
	for k, v := range s.bots {
		out.Bots[k] = *v
	}
	return out
}

// ObservedContacts returns fallback contact counts for a bot: distinct private
// users observed, distinct groups observed and the sum of distinct members
// seen per group.
func (s *Stats) ObservedContacts(botID string) (friends, groups, groupMembers int) {
	if s == nil {
		return 0, 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if botID != "" {
		friends = len(s.privUsers[botID])
	}
	groups = len(s.groups)
	for _, g := range s.groups {
		groupMembers += len(g.Members)
	}
	return friends, groups, groupMembers
}
