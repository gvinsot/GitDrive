package console

import (
	"fmt"
	"html/template"
	"strings"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

// icons are drawn on a 24 by 24 grid, with the color of the text.
var icons = map[string]string{
	"logo":     `<path d="M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V17a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/><circle cx="9" cy="13" r="1.4"/><circle cx="15" cy="13" r="1.4"/><path d="M10.4 13h3.2"/>`,
	"folder":   `<path class="fill" d="M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V17a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`,
	"home":     `<path d="m3 11 9-7 9 7"/><path d="M5.5 9.5V20h13V9.5"/>`,
	"files":    `<path d="M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V17a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`,
	"shield":   `<path d="M12 3 5 6v5.5c0 4.3 2.9 7.8 7 9.5 4.1-1.7 7-5.2 7-9.5V6z"/><path d="m9 12 2.2 2.2L15.2 10"/>`,
	"plug":     `<path d="M9 3v5M15 3v5M6.5 8h11v3.5a5.5 5.5 0 0 1-11 0zM12 17v4"/>`,
	"eye":      `<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12z"/><circle cx="12" cy="12" r="2.8"/>`,
	"user":     `<circle cx="12" cy="8" r="3.8"/><path d="M4.5 20c.8-4 3.7-6 7.5-6s6.7 2 7.5 6"/>`,
	"plus":     `<path d="M12 5v14M5 12h14"/>`,
	"search":   `<circle cx="11" cy="11" r="6.5"/><path d="m16 16 4.5 4.5"/>`,
	"edit":     `<path d="M4 20h4L19 9l-4-4L4 16zM13 7l4 4"/>`,
	"trash":    `<path d="M4.5 7h15M9.5 7V4.5h5V7M6.5 7l1 13h9l1-13M10.5 11v5M13.5 11v5"/>`,
	"download": `<path d="M12 4v11M7.5 11 12 15.5 16.5 11M5 20h14"/>`,
	"external": `<path d="M14 4h6v6M20 4l-9 9M10 5H5v14h14v-5"/>`,
	"refresh":  `<path d="M20 11a8 8 0 0 0-14.5-3.5L4 9.5M4 4.5v5h5M4 13a8 8 0 0 0 14.5 3.5L20 14.5M20 19.5v-5h-5"/>`,
	"chevron":  `<path d="m9 6 6 6-6 6"/>`,
	"down":     `<path d="m6 9 6 6 6-6"/>`,
	"up":       `<path d="M12 19V5.5M6 11l6-6 6 6"/>`,
	"close":    `<path d="m6 6 12 12M18 6 6 18"/>`,
	"menu":     `<path d="M4 7h16M4 12h16M4 17h16"/>`,
	"out":      `<path d="M14 4H5v16h9M10 12h11M17.5 8.5 21 12l-3.5 3.5"/>`,
	"new-file": `<path d="M13.5 3H6v18h12V7.5zM13.5 3v4.5H18M12 11v6M9 14h6"/>`,
	"history":  `<path d="M4 12a8 8 0 1 0 2.6-5.9L4 8.5M4 4v4.5h4.5M12 8v4.3l3 1.8"/>`,
	"warning":  `<path d="M12 4 2.5 20h19zM12 10v4.5M12 17v.5"/>`,
	"lock":     `<path d="M6 11h12v9H6zM8.5 11V8a3.5 3.5 0 0 1 7 0v3"/>`,

	manifest.ProviderGit:         `<path d="M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V17a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`,
	manifest.ProviderRepository:  `<circle cx="7" cy="5.5" r="2.3"/><circle cx="7" cy="18.5" r="2.3"/><circle cx="17" cy="9" r="2.3"/><path d="M7 7.8v8.4M17 11.3c0 3.2-4 3.2-7 4"/>`,
	manifest.ProviderGoogleDrive: `<path d="M8.8 4h6.4L22 15.5 18.8 20H5.2L2 15.5zM8.8 4l6.8 11.5M15.2 4 5.2 20M8.5 15.5H22"/>`,
	manifest.ProviderOneDrive:    `<path d="M7 18.5a4.5 4.5 0 0 1-.6-8.96 6 6 0 0 1 11.2 1.26A3.9 3.9 0 0 1 17.5 18.5z"/>`,
}

// icon draws a decorative icon. name never comes from a request.
func icon(name string) (template.HTML, error) {
	shape, ok := icons[name]
	if !ok {
		return "", fmt.Errorf("unknown icon %q", name)
	}
	return template.HTML(`<svg class="i i-` + name + `" viewBox="0 0 24 24" aria-hidden="true">` + shape + `</svg>`), nil
}

// badge returns the family of a format, which gives its color.
func badge(ext string) string {
	switch ext {
	case "md", "markdown", "docx", "doc", "odt", "rtf":
		return "doc"
	case "json", "yml", "yaml", "toml", "xml":
		return "data"
	case "csv", "xlsx", "xls", "ods":
		return "sheet"
	case "pdf":
		return "pdf"
	}
	switch browserFormats[ext].Kind {
	case "image", "audio", "video":
		return "image"
	}
	return "other"
}

func shortExt(ext string) string {
	if ext == "" || len(ext) > 4 {
		return "···"
	}
	return strings.ToUpper(ext)
}

func formatSize(n int64) string {
	if n < 0 {
		return "–"
	}
	if n < 1024 {
		return fmt.Sprintf("%d o", n)
	}
	v, unit := float64(n)/1024, "Kio"
	for _, next := range []string{"Mio", "Gio", "Tio"} {
		if v < 1024 {
			break
		}
		v, unit = v/1024, next
	}
	return strings.Replace(fmt.Sprintf("%.1f %s", v, unit), ".", ",", 1)
}

func plural(n int, one, many string) string {
	if n < 2 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}
