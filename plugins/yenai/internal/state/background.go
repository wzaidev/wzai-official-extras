package state

import (
	"io"
	"math/rand"
	"net/http"
	"strings"
	"time"
)

// Background is the resolved status page backdrop together with the original
// bytes kept for the "#原图" command.
type Background struct {
	PreviewURI string // downscaled data URI embedded into the HTML
	Original   []byte // original image bytes
	Mime       string
}

const maxBackgroundBytes = 20 << 20

// resolveBackground fetches style.backdrop (5s timeout) or falls back to the
// configured/embedded default background. It never returns an empty preview
// when embedded backgrounds are present.
func (e *Engine) resolveBackground(style StyleConfig) Background {
	url := strings.TrimSpace(style.Backdrop)
	lowerURL := strings.ToLower(url)
	if url != "" && lowerURL != "false" && lowerURL != "none" && lowerURL != "off" {
		if bg, ok := e.fetchRemoteBackground(url); ok {
			return bg
		}
	}
	return e.defaultBackground(style.BackdropDefault)
}

func (e *Engine) fetchRemoteBackground(url string) (Background, bool) {
	if e.bgCache != nil {
		if v, ok := e.bgCache.Get("url:" + url); ok {
			if bg, ok := v.(Background); ok {
				return bg, true
			}
		}
	}
	client := &http.Client{Timeout: 5 * time.Second}
	start := time.Now()
	resp, err := client.Get(url)
	if err != nil {
		e.logDebug("[State] 背景图请求失败，使用默认背景图: " + err.Error())
		return Background{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e.logDebug("[State] 背景图请求失败，使用默认背景图: HTTP " + resp.Status)
		return Background{}, false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBackgroundBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxBackgroundBytes {
		e.logDebug("[State] 背景图响应为空或过大，使用默认背景图")
		return Background{}, false
	}
	mime := detectImageMime(data)
	if mime == "application/octet-stream" {
		if ct := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]); strings.HasPrefix(ct, "image/") {
			mime = ct
		}
	}
	previewData, previewMime, ok := makePreviewJPEG(data, 1200, 82)
	if !ok {
		previewData, previewMime = data, mime
	}
	bg := Background{PreviewURI: dataURI(previewMime, previewData), Original: data, Mime: mime}
	e.logDebug("[State] 背景图片请求成功 " + FormatFileSize(float64(len(data))) + " " + time.Since(start).Round(time.Millisecond).String())
	if e.bgCache != nil {
		e.bgCache.Set("url:"+url, bg, 2*time.Minute)
	}
	return bg, true
}

func (e *Engine) defaultBackground(name string) Background {
	files := e.assets.bgFiles()
	chosen := strings.TrimSpace(name)
	lower := strings.ToLower(chosen)
	if chosen == "" || lower == "random" {
		if len(files) > 0 {
			chosen = files[rand.Intn(len(files))]
		} else {
			chosen = ""
		}
	} else if !strings.ContainsAny(chosen, `/\`) && !hasString(files, chosen) {
		if len(files) > 0 {
			chosen = files[rand.Intn(len(files))]
		} else {
			chosen = ""
		}
	} else if strings.ContainsAny(chosen, `/\`) || strings.Contains(chosen, "..") {
		if len(files) > 0 {
			chosen = files[rand.Intn(len(files))]
		} else {
			chosen = ""
		}
	}
	if chosen == "" {
		return Background{PreviewURI: tinyGIF, Mime: "image/gif"}
	}
	orig, mime, ok := e.assets.bgOriginal(chosen)
	if !ok {
		return Background{PreviewURI: tinyGIF, Mime: "image/gif"}
	}
	preview := e.assets.bgPreviewURI(chosen)
	if preview == "" {
		preview = dataURI(mime, orig)
	}
	return Background{PreviewURI: preview, Original: orig, Mime: mime}
}

func hasString(list []string, s string) bool {
	for _, it := range list {
		if it == s {
			return true
		}
	}
	return false
}
