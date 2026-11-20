package harvest_test

import (
	"reflect"
	"testing"

	"odda-fas/internal/harvest"
)

func TestLinksRegexPassOnJSONBody(t *testing.T) {
	body := []byte(`{"next":"/api/v2/users?page=2","cdn":"https://cdn.example.com/app.js",` +
		`"bad":"javascript:void(0)","contact":"mailto:x@y.z","phone":"tel:+1","blob":"data:text/plain,hi"}`)
	got := harvest.LinksFromBody("application/json", body)
	want := []string{"https://cdn.example.com/app.js", "/api/v2/users?page=2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links = %v, want %v", got, want)
	}
}

func TestLinksHTMLAttributesAndInlineScript(t *testing.T) {
	body := []byte(`<html><body>
<a href="/x">go</a>
<script src="/app.js"></script>
<form action="/post"><input name="q"></form>
<a href="mailto:skip@me">m</a>
<script>fetch("https://api.example.com/v1/users?limit=10");</script>
</body></html>`)
	got := harvest.LinksFromBody("text/html", body)
	want := []string{"/x", "/app.js", "/post", "https://api.example.com/v1/users?limit=10"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links = %v, want %v", got, want)
	}
}

func TestLinksFromJSConcatenation(t *testing.T) {
	js := []byte(`const base = "https://api.example.com";
fetch(base + "/v2/items?id=7");
fetch("https://api.example.com" + "/v3/items?id=9");
xhr.open("GET", "https://static.example.com/report.pdf");`)
	got := harvest.LinksFromJS(js)
	// literal+literal concatenation is resolved into one URL —
	// the capability the regex pass cannot replicate.
	if !contains(got, "https://api.example.com/v3/items?id=9") {
		t.Fatalf("concatenated literal URL missing from %v", got)
	}
	// variable concatenation yields the parts; both are still Links.
	if !contains(got, "https://api.example.com") || !contains(got, "/v2/items?id=7") {
		t.Fatalf("variable concat parts missing from %v", got)
	}
	if !contains(got, "https://static.example.com/report.pdf") {
		t.Fatalf("direct URL missing from %v", got)
	}
}

func TestSecretsRegexPass(t *testing.T) {
	body := []byte(`leak: AKIAIOSFODNN7EXAMPLE and
-----BEGIN RSA PRIVATE KEY-----
MIIB
-----END RSA PRIVATE KEY-----
token "ghp_" + padding`)
	got := harvest.SecretsFromBody("text/plain", body)
	kinds := map[string]string{}
	for _, s := range got {
		kinds[s.Kind] = s.Value
	}
	if kinds["aws-access-key"] != "AKIAIOSFODNN7EXAMPLE" {
		t.Fatalf("aws key not found: %+v", got)
	}
	if _, ok := kinds["private-key"]; !ok {
		t.Fatalf("private key not found: %+v", got)
	}
}

func TestSecretsFromJS(t *testing.T) {
	js := []byte(`config = {awsKey: "AKIAIOSFODNN7EXAMPLE", region: "us-east-1"};`)
	got := harvest.SecretsFromJS(js)
	found := false
	for _, s := range got {
		if s.Value == "AKIAIOSFODNN7EXAMPLE" {
			found = true
			if s.Kind == "" {
				t.Fatalf("secret kind empty: %+v", s)
			}
		}
	}
	if !found {
		t.Fatalf("jsluice secret missing from %v", got)
	}
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}
