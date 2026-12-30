package groupadmin

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
)

type cronField struct {
	allowed map[int]bool
	any     bool
}

func parseCronField(expr string, min, max int) (*cronField, error) {
	f := &cronField{allowed: map[int]bool{}}
	for _, part := range strings.Split(expr, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("empty field")
		}
		step := 1
		if idx := strings.Index(part, "/"); idx >= 0 {
			s := part[idx+1:]
			n, err := strconv.Atoi(s)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("bad step")
			}
			step = n
			part = part[:idx]
		}
		if part == "*" || part == "?" {
			for v := min; v <= max; v += step {
				f.allowed[normalizeDow(v, max)] = true
			}
			if step == 1 && min <= max {
				// any is only true when every value in range is allowed.
				all := true
				for v := min; v <= max; v++ {
					if !f.allowed[normalizeDow(v, max)] {
						all = false
						break
					}
				}
				f.any = all
			}
			continue
		}
		if idx := strings.Index(part, "-"); idx > 0 {
			a, err1 := strconv.Atoi(part[:idx])
			b, err2 := strconv.Atoi(part[idx+1:])
			if err1 != nil || err2 != nil || a > b || a < min || b > max {
				return nil, fmt.Errorf("bad range")
			}
			for v := a; v <= b; v += step {
				f.allowed[normalizeDow(v, max)] = true
			}
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < min || n > max {
			return nil, fmt.Errorf("bad value")
		}
		f.allowed[normalizeDow(n, max)] = true
	}
	if len(f.allowed) == 0 {
		return nil, fmt.Errorf("no values")
	}
	if !f.any {
		// For day-of-week 7 maps to 0; max might be 7 and 0 not in range.
		if max == 7 {
			all := true
			for v := 0; v <= 6; v++ {
				if !f.allowed[v] {
					all = false
					break
				}
			}
			f.any = all
		}
	}
	return f, nil
}

func normalizeDow(v, max int) int {
	if max == 7 && v == 7 {
		return 0
	}
	return v
}

type cronSpec struct {
	seconds  *cronField
	minutes  *cronField
	hours    *cronField
	dom      *cronField
	months   *cronField
	dow      *cronField
	expr     string
	secOnly0 bool
}

var cronFieldCounts = []struct {
	min, max int
}{{0, 59}, {0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}

// ParseCron accepts 5-field (min hour dom mon dow) or 6-field (sec min hour
// dom mon dow) expressions; '?' is accepted as '*'.
func ParseCron(expr string) (*cronSpec, error) {
	expr = strings.TrimSpace(expr)
	fields := strings.Fields(expr)
	if len(fields) == 5 {
		fields = append([]string{"0"}, fields...)
	} else if len(fields) != 6 {
		return nil, fmt.Errorf("cron expression must have 5 or 6 fields")
	}
	spec := &cronSpec{expr: expr}
	parsed := make([]*cronField, 6)
	for i, raw := range fields {
		f, err := parseCronField(raw, cronFieldCounts[i].min, cronFieldCounts[i].max)
		if err != nil {
			return nil, err
		}
		parsed[i] = f
	}
	spec.seconds, spec.minutes, spec.hours = parsed[0], parsed[1], parsed[2]
	spec.dom, spec.months, spec.dow = parsed[3], parsed[4], parsed[5]
	spec.secOnly0 = len(spec.seconds.allowed) == 1 && spec.seconds.allowed[0]
	return spec, nil
}

func (c *cronSpec) match(t time.Time) bool {
	if !c.seconds.allowed[t.Second()] || !c.minutes.allowed[t.Minute()] || !c.hours.allowed[t.Hour()] || !c.months.allowed[int(t.Month())] {
		return false
	}
	domMatch := c.dom.allowed[t.Day()]
	dow := int(t.Weekday()) // Sunday=0
	dowMatch := c.dow.allowed[dow]
	if !c.dom.any && !c.dow.any {
		return domMatch && dowMatch
	}
	if !c.dom.any && c.dow.any {
		return domMatch
	}
	if c.dom.any && !c.dow.any {
		return dowMatch
	}
	return true
}

// Next returns the next time strictly after `after` matching the schedule.
func (c *cronSpec) Next(after time.Time) (time.Time, bool) {
	if c == nil {
		return time.Time{}, false
	}
	limit := after.AddDate(6, 0, 0)
	if c.secOnly0 {
		t := after.Truncate(time.Minute).Add(time.Minute)
		for t.Before(limit) {
			if c.match(t) {
				return t, true
			}
			t = t.Add(time.Minute)
		}
		return time.Time{}, false
	}
	t := after.Truncate(time.Second).Add(time.Second)
	for t.Before(limit) {
		if c.match(t) {
			return t, true
		}
		t = t.Add(time.Second)
	}
	return time.Time{}, false
}

func parseDailyOrCron(arg string) (*cronSpec, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return nil, fmt.Errorf("empty schedule")
	}
	re := regexp.MustCompile(`^(\d{1,2})[:：](\d{1,2})$`)
	if m := re.FindStringSubmatch(arg); m != nil {
		hour, _ := strconv.Atoi(m[1])
		min, _ := strconv.Atoi(m[2])
		if hour < 0 || hour > 23 || min < 0 || min > 59 {
			return nil, fmt.Errorf("invalid time")
		}
		expr := fmt.Sprintf("0 %d %d * * *", min, hour)
		return ParseCron(expr)
	}
	return ParseCron(arg)
}

// ---------- scheduled whole-group mute tasks ----------

type muteTask struct {
	Key     string
	GroupID string
	Type    string // "禁言" | "解禁"
	Expr    string
	Spec    *cronSpec
	Adapter string
	BotID   string
	timer   *ycommon.TimerEntry
	stopped bool
}

type taskState struct {
	mu    sync.Mutex
	tasks map[string]*muteTask
}

func newTaskState() *taskState {
	return &taskState{tasks: map[string]*muteTask{}}
}

func taskKey(groupID, typ string) string { return groupID + "|" + typ }

func (s *taskState) stopAll() {
	s.mu.Lock()
	tasks := make([]*muteTask, 0, len(s.tasks))
	var timers []*ycommon.TimerEntry
	for _, t := range s.tasks {
		t.stopped = true
		if t.timer != nil {
			timers = append(timers, t.timer)
			t.timer = nil
		}
		tasks = append(tasks, t)
	}
	s.tasks = map[string]*muteTask{}
	s.mu.Unlock()
	for _, timer := range timers {
		timer.Stop()
	}
	_ = tasks
}

func (m *Module) scheduleTask(t *muteTask) {
	if t == nil || t.Spec == nil {
		return
	}
	next, ok := t.Spec.Next(time.Now())
	if !ok {
		return
	}
	delay := time.Until(next)
	if delay < 0 {
		delay = 0
	}
	entry := m.timers.After(delay, func() {
		m.tasks.mu.Lock()
		active := m.tasks.tasks[t.Key] == t && !t.stopped
		m.tasks.mu.Unlock()
		if !active {
			return
		}
		enable := t.Type == "禁言"
		_, err := ycommon.CallAPIHost(m.rt.Host, t.Adapter, t.BotID, "set_group_whole_ban", map[string]any{
			"group_id": t.GroupID, "enable": enable,
		})
		if err != nil {
			m.rt.Host.Log("error", fmt.Sprintf("groupadmin scheduled %s for %s failed: %v", t.Type, t.GroupID, err))
		} else {
			m.rt.Host.Log("info", fmt.Sprintf("groupadmin scheduled %s for %s done", t.Type, t.GroupID))
		}
		m.tasks.mu.Lock()
		stillActive := m.tasks.tasks[t.Key] == t && !t.stopped
		m.tasks.mu.Unlock()
		if stillActive {
			m.scheduleTask(t)
		}
	})
	m.tasks.mu.Lock()
	if t.stopped || m.tasks.tasks[t.Key] != t {
		m.tasks.mu.Unlock()
		entry.Stop()
		return
	}
	t.timer = entry
	m.tasks.mu.Unlock()
}

func (m *Module) addMuteTask(groupID, typ, expr string, spec *cronSpec, adapter, botID string) bool {
	key := taskKey(groupID, typ)
	m.tasks.mu.Lock()
	if _, exists := m.tasks.tasks[key]; exists {
		m.tasks.mu.Unlock()
		return false
	}
	t := &muteTask{Key: key, GroupID: groupID, Type: typ, Expr: expr, Spec: spec, Adapter: adapter, BotID: botID}
	m.tasks.tasks[key] = t
	m.tasks.mu.Unlock()
	m.scheduleTask(t)
	return true
}

func (m *Module) delMuteTask(groupID, typ string) bool {
	key := taskKey(groupID, typ)
	m.tasks.mu.Lock()
	t := m.tasks.tasks[key]
	var timer *ycommon.TimerEntry
	if t != nil {
		delete(m.tasks.tasks, key)
		t.stopped = true
		timer = t.timer
		t.timer = nil
	}
	m.tasks.mu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	return t != nil
}

func (m *Module) listMuteTasks() []muteTask {
	m.tasks.mu.Lock()
	defer m.tasks.mu.Unlock()
	out := make([]muteTask, 0, len(m.tasks.tasks))
	for _, t := range m.tasks.tasks {
		out = append(out, *t)
	}
	return out
}
