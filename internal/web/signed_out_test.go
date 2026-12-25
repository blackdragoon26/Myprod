package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSignedOutActionAnswersJSONRequestsWith401(t *testing.T) {
	s := &server{password: "secret"}
	req := httptest.NewRequest(http.MethodPost, "/action", strings.NewReader("action=app-deploy&app=sample-api"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	s.handleAction(rec, req)

	if rec.Code != http.StatusUnauthorized || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("status=%d content-type=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var got actionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Output != "" || !strings.Contains(got.Error, "sign in again") {
		t.Fatalf("response = %#v", got)
	}
}

func TestSignedOutActionStillRedirectsPlainForms(t *testing.T) {
	s := &server{password: "secret"}
	rec := httptest.NewRecorder()
	s.handleAction(rec, httptest.NewRequest(http.MethodPost, "/action", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
}
