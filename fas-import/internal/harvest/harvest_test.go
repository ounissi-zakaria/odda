package harvest_test

import (
	"reflect"
	"testing"

	"odda-fas/internal/harvest"
)

func TestWordsTokenizesBothSplits(t *testing.T) {
	got := harvest.Words([]byte("Payments API v2: user-id and payment_status!"))
	want := []string{"Payments", "API", "user-id", "and", "payment_status", "user", "payment", "status"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Words = %v, want %v", got, want)
	}
}

func TestWordsMinLengthThree(t *testing.T) {
	got := harvest.Words([]byte("a bb ccc dd-ee"))
	want := []string{"ccc", "dd-ee"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Words = %v, want %v", got, want)
	}
}

func TestJSONKeysNestedParentChild(t *testing.T) {
	body := []byte(`{"user":{"name":"x","roles":["a"]},"pageSize":10,"users":[{"id":1}]}`)
	got := harvest.CandidatesFromBody("application/json", body)
	want := []string{"user", "user[name]", "user[roles]", "pageSize", "users", "users[id]"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("JSON keys = %v, want %v", got, want)
	}
}

func TestHTMLFormAndHrefCandidates(t *testing.T) {
	body := []byte(`<html><body>
<form><input name="username"><textarea name="bio"></textarea>
<select name="country"></select><button name="go"></button></form>
<a href='/x?a=1&b=2'>link</a><a href='/y'>nolink</a>
</body></html>`)
	got := harvest.CandidatesFromBody("text/html", body)
	want := []string{"username", "bio", "country", "go", "a", "b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("HTML candidates = %v, want %v", got, want)
	}
}

func TestCandidatesFromRequest(t *testing.T) {
	request := []byte("POST /app?id=5&sort=asc HTTP/1.1\r\n" +
		"Host: example.com\r\n" +
		"Content-Type: application/x-www-form-urlencoded\r\n" +
		"Cookie: session=abc; theme=dark\r\n" +
		"\r\n" +
		"name=alice&pw=x")
	got := harvest.CandidatesFromRequest(request)
	want := []string{"id", "sort", "name", "pw", "session", "theme"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request candidates = %v, want %v", got, want)
	}
}

func TestCandidatesFromRequestJSONBodyAddsNoFormKeys(t *testing.T) {
	request := []byte("POST /app HTTP/1.1\r\n" +
		"Host: example.com\r\n" +
		"Content-Type: application/json\r\n" +
		"\r\n" +
		`{"amount": 5}`)
	got := harvest.CandidatesFromRequest(request)
	want := []string{"amount"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request candidates = %v, want %v", got, want)
	}
}
