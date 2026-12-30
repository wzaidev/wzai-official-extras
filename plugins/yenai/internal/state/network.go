package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	colorDelayGood    = "#188038"
	colorDelayAverage = "#d68100"
	colorDelayBad     = "#F44336"
	colorStatusOK     = "#188038"
	colorStatusInfo   = "#03A9F4"
	colorStatusWarn   = "#FF9800"
	colorStatusBad    = "#F44336"
	colorStatusDanger = "#9C27B0"
	netTestCacheTTL   = 15 * time.Second
)

func statusSpan(status int) template.HTML {
	color := ""
	switch {
	case status >= 500:
		color = colorStatusDanger
	case status >= 400:
		color = colorStatusBad
	case status >= 300:
		color = colorStatusWarn
	case status >= 200:
		color = colorStatusOK
	case status >= 100:
		color = colorStatusInfo
	}
	if color == "" {
		return template.HTML(fmt.Sprintf("<span style='color:%s'>%d</span>", "", status))
	}
	return template.HTML(fmt.Sprintf("<span style='color:%s'>%d</span>", color, status))
}

func delaySpan(ms int64) template.HTML {
	color := colorDelayGood
	if ms > 2000 {
		color = colorDelayBad
	} else if ms > 500 {
		color = colorDelayAverage
	}
	return template.HTML(fmt.Sprintf("<span style='color:%s'>%dms</span>", color, ms))
}

func errorSpan(msg string) template.HTML {
	return template.HTML(fmt.Sprintf("<span style='color:%s'>%s</span>", colorDelayBad, htmlEscape(msg)))
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "'", "&#39;", `"`, "&#34;")
	return r.Replace(s)
}

func classifyNetError(err error) string {
	if err == nil {
		return "Error"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "Timeout"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "Timeout"
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") {
		return "Timeout"
	}
	if strings.Contains(msg, "econnreset") || strings.Contains(msg, "connection reset") || strings.Contains(msg, "reset by peer") {
		return "Econnreset"
	}
	return "Error"
}

func testSite(site SiteConfig, timeoutMS int) PSItem {
	if timeoutMS <= 0 {
		timeoutMS = 5000
	}
	timeout := time.Duration(timeoutMS) * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, site.URL, nil)
	if err != nil {
		return PSItem{Name: site.Name, Status: errorSpan("-"), Delay: errorSpan("Error")}
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; wzai-yenai-status/1.0)")
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		msg := classifyNetError(err)
		return PSItem{Name: site.Name, Status: errorSpan("-"), Delay: errorSpan(msg)}
	}
	// Drain a bounded amount so the latency reflects response completion for
	// small pages without downloading huge bodies.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512<<10))
	_ = resp.Body.Close()
	delay := time.Since(start).Milliseconds()
	return PSItem{
		Name:   site.Name,
		Status: statusSpan(resp.StatusCode),
		Delay:  delaySpan(delay),
	}
}

// networkTests returns the website latency test rows, cached for 15s per
// config. Errors are represented inline as coloured spans just like
// Network.js; the panel never fails because a site is unreachable.
func (e *Engine) networkTests(ps PSTestConfig, isPro bool) []PSItem {
	if !ShowEnabled(ps.Show, isPro) || len(ps.List) == 0 {
		return nil
	}
	timeout := ps.Timeout
	if timeout <= 0 {
		timeout = 5000
	}
	concur := ps.ConcurNum
	if concur <= 0 {
		concur = 1
	}
	if e.psCache == nil {
		return nil
	}
	keyRaw, _ := json.Marshal(struct {
		List    []SiteConfig `json:"list"`
		Timeout int          `json:"timeout"`
		Concur  int          `json:"concur"`
	}{ps.List, timeout, concur})
	key := string(keyRaw)
	if v, ok := e.psCache.Get(key); ok {
		if items, ok := v.([]PSItem); ok {
			out := make([]PSItem, len(items))
			copy(out, items)
			return out
		}
	}
	results := make([]PSItem, len(ps.List))
	jobs := make(chan int)
	if concur > len(ps.List) {
		concur = len(ps.List)
	}
	var wg sync.WaitGroup
	for w := 0; w < concur; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				results[i] = testSite(ps.List[i], timeout)
			}
		}()
	}
	for i := range ps.List {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	e.psCache.Set(key, results, netTestCacheTTL)
	out := make([]PSItem, len(results))
	copy(out, results)
	return out
}
