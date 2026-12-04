package config

import "testing"

func TestNormalizeBaseURL(t *testing.T) {
	for _, test := range []struct {
		input string
		want  string
	}{
		{input: "/", want: "/"},
		{input: " /myproject/ ", want: "/myproject"},
		{input: "/api_v1/zip-codes", want: "/api_v1/zip-codes"},
	} {
		got, err := NormalizeBaseURL(test.input)
		if err != nil || got != test.want {
			t.Errorf("NormalizeBaseURL(%q) = %q, %v; want %q, nil", test.input, got, err, test.want)
		}
	}
	for _, input := range []string{"relative", "/../admin", "/api?x=1", "/api\\admin", "/api%2fadmin", "/Admin"} {
		if got, err := NormalizeBaseURL(input); err == nil {
			t.Errorf("NormalizeBaseURL(%q) = %q, nil; want error", input, got)
		}
	}
	if got, err := NormalizeBaseURL("/api//v1/"); err != nil || got != "/api/v1" {
		t.Errorf("NormalizeBaseURL(repeated slashes) = %q, %v; want /api/v1", got, err)
	}
}
