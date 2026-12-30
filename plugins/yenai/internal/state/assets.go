package state

import (
	"embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

// tinyGIF is a transparent 1x1 GIF used to neutralise the default relative
// background URL in index.css before the real backdrop is applied inline.
const tinyGIF = "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7"

// assets wraps the embedded resources/ tree (rooted at "state/..." and
// "common/...") and caches data URIs, processed CSS/JS and templates.
type assets struct {
	fsys fs.FS

	mu        sync.Mutex
	dataURIs  map[string]string
	bgPreview map[string]string
	woffCache map[string][]byte
	avatarURI string
	avatarOK  bool

	cssOnce   sync.Once
	commonCSS template.CSS
	indexCSS  template.CSS
	styleJS   template.JS
	chartJS   template.JS
	echartsJS template.JS

	tmplOnce     sync.Once
	statusTmpl   *template.Template
	monitorTmpl  *template.Template
	assetInitErr error
}

func newAssets(fsys fs.FS) *assets {
	a := &assets{
		fsys:      fsys,
		dataURIs:  map[string]string{},
		bgPreview: map[string]string{},
		woffCache: map[string][]byte{},
	}
	return a
}

func mimeByExt(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".woff":
		return "font/woff"
	case ".ttf":
		return "font/ttf"
	case ".css":
		return "text/css"
	case ".js":
		return "text/javascript"
	case ".json", ".jsonc":
		return "application/json"
	default:
		return "application/octet-stream"
	}
}

func (a *assets) read(name string) ([]byte, error) {
	if a == nil || a.fsys == nil {
		return nil, fmt.Errorf("state: no embedded assets")
	}
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	return fs.ReadFile(a.fsys, name)
}

// dataURI returns (and caches) the data URI for an embedded resource.
func (a *assets) dataURI(name string) string {
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	a.mu.Lock()
	if uri, ok := a.dataURIs[name]; ok {
		a.mu.Unlock()
		return uri
	}
	a.mu.Unlock()

	data, err := a.read(name)
	if err != nil {
		return ""
	}
	uri := dataURI(mimeByExt(name), data)
	a.mu.Lock()
	a.dataURIs[name] = uri
	a.mu.Unlock()
	return uri
}

// icon returns the data URI of state/icon/<name> as a template.URL. Nested
// names such as "bot-online-status/11.png" are allowed; traversal is rejected.
func (a *assets) icon(name string) template.URL {
	name = strings.TrimSpace(name)
	if name == "" || strings.Contains(name, `\`) || strings.HasPrefix(name, "/") {
		return ""
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return ""
	}
	return template.URL(a.dataURI("state/icon/" + clean))
}

// bgFiles lists the embedded background image file names (sorted).
func (a *assets) bgFiles() []string {
	if a == nil || a.fsys == nil {
		return nil
	}
	names, err := fs.Glob(a.fsys, "state/img/bg/*")
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		if info, err := fs.Stat(a.fsys, n); err == nil && !info.IsDir() {
			out = append(out, path.Base(n))
		}
	}
	sort.Strings(out)
	return out
}

// bgOriginal returns the original embedded background bytes and mime.
func (a *assets) bgOriginal(name string) ([]byte, string, bool) {
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return nil, "", false
	}
	data, err := a.read("state/img/bg/" + name)
	if err != nil {
		return nil, "", false
	}
	return data, detectImageMime(data), true
}

// bgPreviewURI returns a downscaled JPEG data URI for embedding an embedded
// background in the status HTML.
func (a *assets) bgPreviewURI(name string) string {
	a.mu.Lock()
	if uri, ok := a.bgPreview[name]; ok {
		a.mu.Unlock()
		return uri
	}
	a.mu.Unlock()
	data, mime, ok := a.bgOriginal(name)
	if !ok {
		return ""
	}
	uri := ""
	if prev, pmime, ok := makePreviewJPEG(data, 1200, 82); ok {
		uri = dataURI(pmime, prev)
	} else {
		uri = dataURI(mime, data)
	}
	a.mu.Lock()
	a.bgPreview[name] = uri
	a.mu.Unlock()
	return uri
}

// defaultAvatarURI returns a downscaled data URI of default_avatar.jpg (cached).
func (a *assets) defaultAvatarURI() string {
	a.mu.Lock()
	if a.avatarOK {
		uri := a.avatarURI
		a.mu.Unlock()
		return uri
	}
	a.mu.Unlock()
	var uri string
	if data, err := a.read("state/img/default_avatar.jpg"); err == nil {
		if prev, pmime, ok := makePreviewJPEG(data, 256, 80); ok {
			uri = dataURI(pmime, prev)
		} else {
			uri = dataURI(detectImageMime(data), data)
		}
	}
	a.mu.Lock()
	a.avatarURI = uri
	a.avatarOK = true
	a.mu.Unlock()
	return uri
}

var fontFaceRe = regexp.MustCompile(`(?s)@font-face\s*\{[^}]*\}`)
var charsetRe = regexp.MustCompile(`(?m)^\s*@charset\s+[^;]+;\s*`)
var bgDefaultURLRe = regexp.MustCompile(`url\(\s*["']?\.\./img/default_bg\.jpg["']?\s*\)`)

// fontCSS builds @font-face rules with fonts embedded as data URIs.
//
// FZB / NZBZ use the shipped WOFF files, jnt.ttf is converted to WOFF on the
// fly (zlib per table) to keep the document below the host's 8 MiB payload
// limit, and the ~2.3 MB MapleMono Nerd Font is referenced via local() only;
// the panel's FastFetch icons use geometric glyphs from the main fonts.
func (a *assets) fontCSS() string {
	var b strings.Builder
	addFont := func(family, file, format string) {
		data, err := a.read(file)
		if err != nil || len(data) == 0 {
			return
		}
		fmt.Fprintf(&b, "@font-face{font-family:\"%s\";src:url(%s) format(\"%s\");font-display:swap;}\n",
			family, dataURI(mimeByExt(file), data), format)
	}
	addFont("FZB", "common/font/FZB.woff", "woff")
	addFont("NZBZ", "common/font/NZBZ.woff", "woff")

	if ttf, err := a.read("common/font/jnt.ttf"); err == nil && len(ttf) > 0 {
		a.mu.Lock()
		woff, cached := a.woffCache["jnt"]
		a.mu.Unlock()
		if !cached {
			if enc, eerr := encodeWOFF(ttf); eerr == nil && len(enc) > 0 {
				woff = enc
			}
			a.mu.Lock()
			a.woffCache["jnt"] = woff
			a.mu.Unlock()
		}
		if len(woff) > 0 {
			fmt.Fprintf(&b, "@font-face{font-family:\"jnt\";src:url(%s) format(\"woff\");font-display:swap;}\n",
				dataURI("font/woff", woff))
		} else {
			fmt.Fprintf(&b, "@font-face{font-family:\"jnt\";src:url(%s) format(\"truetype\");font-display:swap;}\n",
				dataURI("font/ttf", ttf))
		}
	}
	// MapleMono is not embedded (payload budget); use a local copy if present.
	b.WriteString("@font-face{font-family:\"MapleMono\";src:local(\"Maple Mono NF\"),local(\"MapleMono\");}\n")
	return b.String()
}

func (a *assets) initCSSJS() {
	a.cssOnce.Do(func() {
		var common string
		if raw, err := a.read("common/common.css"); err == nil {
			s := fontFaceRe.ReplaceAllString(string(raw), "")
			s = charsetRe.ReplaceAllString(s, "")
			s = strings.ReplaceAll(s, "/*# sourceMappingURL=common.css.map */", "")
			common = "@charset \"UTF-8\";\n" + a.fontCSS() + s
		}
		a.commonCSS = template.CSS(common)

		var index string
		if raw, err := a.read("state/css/index.css"); err == nil {
			index = bgDefaultURLRe.ReplaceAllString(string(raw), `url("`+tinyGIF+`")`)
		}
		a.indexCSS = template.CSS(index)

		if raw, err := a.read("state/js/style.js"); err == nil {
			a.styleJS = template.JS(string(raw))
		}
		if raw, err := a.read("state/js/chart.js"); err == nil {
			a.chartJS = template.JS(string(raw))
		}
		if raw, err := a.read("state/js/modules/echarts.min.js"); err == nil {
			js := string(raw)
			// Guard against an accidental closing script tag in the bundle.
			js = strings.ReplaceAll(js, "</script", `<\/script`)
			a.echartsJS = template.JS(js)
		}
	})
}

func (a *assets) funcMap() template.FuncMap {
	return template.FuncMap{
		"icon": a.icon,
	}
}

func (a *assets) templates() (*template.Template, *template.Template, error) {
	a.tmplOnce.Do(func() {
		funcs := a.funcMap()
		status, err := template.New("status").Funcs(funcs).ParseFS(templateFS, "templates/status.html.tmpl")
		if err != nil {
			a.assetInitErr = fmt.Errorf("state: parse status template: %w", err)
			return
		}
		a.statusTmpl = status
		monitor, err := template.New("monitor").Funcs(funcs).ParseFS(templateFS, "templates/monitor.html.tmpl")
		if err != nil {
			a.assetInitErr = fmt.Errorf("state: parse monitor template: %w", err)
			return
		}
		a.monitorTmpl = monitor
	})
	return a.statusTmpl, a.monitorTmpl, a.assetInitErr
}

func b64(data []byte) string {
	return base64.StdEncoding.EncodeToString(data)
}
