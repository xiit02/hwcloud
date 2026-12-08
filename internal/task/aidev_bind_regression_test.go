package task

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type aidevRoundTripFunc func(*http.Request) (*http.Response, error)

func (f aidevRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func aidevMockResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestAidevSessionRetriesGatewayThenReusesToken(t *testing.T) {
	calls := 0
	c := &aidevClient{cookie: "demo=value", ua: "test", http: &http.Client{Timeout: time.Second, Transport: aidevRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/v1/auth/huawei/eui-session":
			calls++
			if calls == 1 {
				return aidevMockResponse(504, "gateway timeout"), nil
			}
			return aidevMockResponse(200, `{"data":{"access_token":"test-token"}}`), nil
		case "/api/v1/growth/gitcode/binding":
			if r.Header.Get("Authorization") != "Bearer test-token" {
				t.Fatal("missing token")
			}
			return aidevMockResponse(200, `{"data":{"bound":true,"binding":{"gitcode_username":"test-user"}}}`), nil
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
			return nil, nil
		}
	})}}
	token, err := c.accessToken()
	if err != nil {
		t.Fatal(err)
	}
	bound, user, err := c.bindingStatus(token)
	if err != nil || !bound || user != "test-user" {
		t.Fatalf("unexpected binding %v %q %v", bound, user, err)
	}
	if calls != 2 {
		t.Fatalf("expected one retry and no extra token bootstrap: %d", calls)
	}
}

func TestAidevSessionRetryIsBounded(t *testing.T) {
	for _, status := range []int{401, 504} {
		calls := 0
		c := &aidevClient{http: &http.Client{Transport: aidevRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return aidevMockResponse(status, "failure"), nil
		})}}
		_, err := c.accessToken()
		if err == nil {
			t.Fatal("expected error")
		}
		want := 1
		if status == 504 {
			want = 2
		}
		if calls != want {
			t.Fatalf("status %d: got %d attempts, want %d", status, calls, want)
		}
	}
}
