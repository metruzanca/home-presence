package web

import (
	"fmt"
	"html/template"
	"strings"

	"github.com/dimmerz92/go-lucide-icons/htmlicons"
)

// iconNames lists the Lucide icons used by the dashboard. Parsing only these
// keeps every page template small; the embedded icon set stays in the module.
var iconNames = []string{
	"arrow-left", "calendar-clock", "calendar-days", "check",
	"check-check", "clock", "history", "house", "info", "menu", "monitor", "plus",
	"route", "router", "settings", "target", "trash-2", "users", "x",
}

// addIcons loads the generated Lucide templates into a page template set.
func addIcons(t *template.Template) error {
	for _, name := range iconNames {
		src, err := htmlicons.GetHtmlFile(name)
		if err != nil {
			return fmt.Errorf("load icon %s: %w", name, err)
		}
		// Icons sit next to text, so keep them out of the accessibility tree.
		src = []byte(strings.Replace(string(src), "<svg", `<svg aria-hidden="true"`, 1))
		if _, err := t.Parse(string(src)); err != nil {
			return fmt.Errorf("parse icon %s: %w", name, err)
		}
	}
	return nil
}
