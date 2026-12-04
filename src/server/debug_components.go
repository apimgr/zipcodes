package server

import (
	"fmt"
	"net/http"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

type componentGalleryVariant struct {
	Theme string
	Dir   string
	Label string
}

type componentGalleryPage struct {
	Lang        string
	Variants    []componentGalleryVariant
	Rows        []componentGalleryRow
	ButtonSizes []string
	InputSizes  []string
	ToggleSizes []string
	TileSizes   []string
}

type componentGalleryRow struct {
	ZIP  string
	City string
}

func (s *Server) handleDebugComponents(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	variants := make([]componentGalleryVariant, 0, 6)
	for _, theme := range []string{"dark", "light", "auto"} {
		for _, direction := range []string{"ltr", "rtl"} {
			directionLabel := i18n.T(lang, "web.shell.gallery."+direction, nil)
			label := i18n.T(lang, "web.shell.gallery.variant", map[string]any{"theme": i18n.T(lang, "theme."+theme, nil), "direction": directionLabel})
			variants = append(variants, componentGalleryVariant{Theme: theme, Dir: direction, Label: label})
		}
	}
	rows := make([]componentGalleryRow, 0, 25)
	// The gallery deliberately uses localized place names in synthetic ZIP rows;
	// the long onion, token, and name fixtures in its template exercise wrapping.
	cityKeys := []string{"beverly_hills", "los_angeles", "new_york"}
	for index := 1; index <= 25; index++ {
		city := i18n.T(lang, "web.shell.gallery."+cityKeys[(index-1)%len(cityKeys)], nil)
		rows = append(rows, componentGalleryRow{ZIP: fmt.Sprintf("%05d", index), City: city})
	}
	page := componentGalleryPage{
		Lang: lang, Variants: variants, Rows: rows,
		ButtonSizes: []string{"sm", "md", "lg", "xl"}, InputSizes: []string{"sm", "md", "lg"},
		ToggleSizes: []string{"sm", "md", "lg"}, TileSizes: []string{"sm", "md", "lg", "xl"},
	}
	body, err := renderPageTemplate(r, "template/page/debug_components.tmpl", "gallery", page)
	if err != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	dialogs, err := renderPageTemplate(r, "template/page/debug_components.tmpl", "gallery-dialogs", page)
	if err != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	title := i18n.T(lang, "web.shell.debug_components", nil)
	s.writePublicPage(w, r, publicPage{Title: title, PageHeading: title, Body: body, Dialogs: dialogs, NoIndex: true})
}
