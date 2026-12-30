package state

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/mem"
)

// collectRedis reads INFO and CONFIG GET maxmemory from a Redis server over a
// minimal RESP client. It returns nil (hidden section) when show_redis_info is
// disabled, redis_addr is empty or the server is unreachable.
func (e *Engine) collectRedis(cfg StateConfig, isPro bool) *RedisView {
	if !ShowEnabled(cfg.ShowRedisInfo, isPro) {
		return nil
	}
	addr := strings.TrimSpace(cfg.RedisAddr)
	if addr == "" {
		return nil
	}
	infoText, maxMemory, err := fetchRedis(addr)
	if err != nil {
		e.logDebug("[State][Redis] 获取 Redis 信息失败: " + err.Error())
		return nil
	}
	return parseRedisInfo(infoText, maxMemory)
}

func fetchRedis(addr string) (info string, maxMemory int64, err error) {
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return "", 0, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	br := bufio.NewReader(conn)

	if _, err := conn.Write([]byte("*1\r\n$4\r\nINFO\r\n")); err != nil {
		return "", 0, err
	}
	val, err := readRESP(br)
	if err != nil {
		return "", 0, err
	}
	s, ok := val.(string)
	if !ok {
		return "", 0, errors.New("redis: INFO reply is not a bulk string")
	}
	info = s

	// CONFIG GET maxmemory is best-effort: some servers disable CONFIG.
	if _, werr := conn.Write([]byte("*3\r\n$6\r\nCONFIG\r\n$3\r\nGET\r\n$9\r\nmaxmemory\r\n")); werr == nil {
		if reply, rerr := readRESP(br); rerr == nil {
			if arr, ok := reply.([]any); ok && len(arr) >= 2 {
				if v, ok := arr[1].(string); ok {
					if n, perr := strconv.ParseInt(strings.TrimSpace(v), 10, 64); perr == nil {
						maxMemory = n
					}
				}
			}
		}
	}
	return info, maxMemory, nil
}

func readRESP(r *bufio.Reader) (any, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return nil, errors.New("redis: empty RESP line")
	}
	switch line[0] {
	case '+':
		return line[1:], nil
	case '-':
		return nil, errors.New("redis: " + line[1:])
	case ':':
		return line[1:], nil
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		return string(buf[:n]), nil
	case '*':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		arr := make([]any, 0, n)
		for i := 0; i < n; i++ {
			v, err := readRESP(r)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		return arr, nil
	default:
		return nil, fmt.Errorf("redis: unexpected RESP prefix %q", line[0])
	}
}

func parseRedisInfo(info string, maxMemory int64) *RedisView {
	sections := map[string]map[string]string{}
	keyspaceRaw := map[string]string{}
	current := ""
	info = strings.ReplaceAll(info, "\r\n", "\n")
	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			current = strings.TrimSpace(line[1:])
			if sections[current] == nil {
				sections[current] = map[string]string{}
			}
			continue
		}
		idx := strings.Index(line, ":")
		if idx < 0 || current == "" {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		value := strings.TrimSpace(line[idx+1:])
		if current == "Keyspace" {
			keyspaceRaw[key] = value
		} else {
			sections[current][key] = value
		}
	}
	memSec, clients, statsSec, server := sections["Memory"], sections["Clients"], sections["Stats"], sections["Server"]
	if memSec == nil || clients == nil || statsSec == nil || server == nil || statsSec["total_commands_processed"] == "" {
		return nil
	}
	usedMemory, err := strconv.ParseInt(strings.TrimSpace(memSec["used_memory"]), 10, 64)
	if err != nil || usedMemory < 0 {
		return nil
	}
	effectiveMax := maxMemory
	if effectiveMax <= 0 {
		if vm, verr := mem.VirtualMemory(); verr == nil && vm != nil {
			effectiveMax = int64(vm.Total)
		}
	}
	if effectiveMax <= 0 {
		return nil
	}
	usagePct := float64(usedMemory) / float64(effectiveMax) * 100
	uptime := int64(0)
	if n, perr := strconv.ParseInt(strings.TrimSpace(server["uptime_in_seconds"]), 10, 64); perr == nil {
		uptime = n
	}
	view := &RedisView{
		RedisVersion:        server["redis_version"],
		Uptime:              FormatDuration(uptime, true),
		MemoryUsage:         fmt.Sprintf("%.2f%%", usagePct),
		UsedMemoryHuman:     memSec["used_memory_human"],
		UsedMemoryPeakHuman: memSec["used_memory_peak_human"],
		ConnectedClients:    clients["connected_clients"],
		BlockedClients:      clients["blocked_clients"],
		TotalCommands:       FormatCommas(strings.TrimSpace(statsSec["total_commands_processed"])),
		Maxmemory:           "",
	}
	if maxMemory > 0 {
		view.Maxmemory = FormatFileSize(float64(maxMemory))
	}
	dbs := make([]string, 0, len(keyspaceRaw))
	for db := range keyspaceRaw {
		dbs = append(dbs, db)
	}
	sort.Slice(dbs, func(i, j int) bool {
		ni, ei := dbNumber(dbs[i])
		nj, ej := dbNumber(dbs[j])
		if ei == nil && ej == nil && ni != nj {
			return ni < nj
		}
		return dbs[i] < dbs[j]
	})
	for _, db := range dbs {
		kv := map[string]string{}
		for _, pair := range strings.Split(keyspaceRaw[db], ",") {
			parts := strings.SplitN(strings.TrimSpace(pair), "=", 2)
			if len(parts) == 2 {
				kv[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
			}
		}
		view.Keyspace = append(view.Keyspace, RedisKeyRow{
			DB:      db,
			Keys:    kv["keys"],
			Expires: kv["expires"],
			AvgTTL:  kv["avg_ttl"],
		})
	}
	return view
}

func dbNumber(db string) (int, error) {
	return strconv.Atoi(strings.TrimPrefix(strings.ToLower(db), "db"))
}
