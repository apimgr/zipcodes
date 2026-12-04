package server

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
	"reflect"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

//go:embed template/layout/*.tmpl template/partial/*.tmpl template/partial/public/*.tmpl template/page/*.tmpl
var webTemplateFiles embed.FS

func parseWebTemplate(page string) *template.Template {
	return template.Must(template.New("web").Funcs(webTemplateFuncs()).ParseFS(
		webTemplateFiles,
		"template/layout/base.tmpl",
		"template/layout/public.tmpl",
		"template/partial/*.tmpl",
		"template/partial/public/*.tmpl",
		page,
	))
}

func renderPageTemplate(r *http.Request, page, name string, data any) (template.HTML, error) {
	var output bytes.Buffer
	if err := parseWebTemplate(page).ExecuteTemplate(&output, name, pageTemplateData(r, data)); err != nil {
		return "", err
	}
	return template.HTML(output.String()), nil
}

func pageTemplateData(r *http.Request, data any) map[string]any {
	values := map[string]any{"BaseURL": requestBasePath(r), "CSPNonce": cspNonceFromRequest(r), "NoJS": noJSHTMLRequest(r), "TimeZone": i18n.RequestTimeZone(r)}
	if flash, ok := r.Context().Value(visitorFlashContextKey{}).(visitorFlashMessage); ok {
		values["VisitorFlash"] = flash
	}
	value := reflect.ValueOf(data)
	if !value.IsValid() {
		return values
	}
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return values
		}
		value = value.Elem()
	}
	switch value.Kind() {
	case reflect.Struct:
		typeInfo := value.Type()
		for index := 0; index < value.NumField(); index++ {
			field := typeInfo.Field(index)
			if field.IsExported() {
				values[field.Name] = value.Field(index).Interface()
			}
		}
	case reflect.Map:
		if value.Type().Key().Kind() == reflect.String {
			iterator := value.MapRange()
			for iterator.Next() {
				values[iterator.Key().String()] = iterator.Value().Interface()
			}
		}
	}
	return values
}

func noJSHTMLRequest(r *http.Request) bool {
	return r != nil && r.URL != nil && !strings.HasPrefix(r.URL.Path, "/api/") && frontendPageFormat(r) == "html" && isTextBrowser(r.UserAgent())
}
