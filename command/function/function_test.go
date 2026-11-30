package function

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
	"github.com/OpenViCloud/titan-cli/wait"
)

func TestSecretVersion_LatestOrAPositiveWholeNumber_NothingElse(t *testing.T) {
	cases := []struct {
		text string
		want any
		ok   bool
	}{
		{"latest", "latest", true},
		{"1", 1, true},
		{"3", 3, true},
		{"007", 7, true},
		{"2147483647", 2147483647, true},
		{"2147483648", nil, false},
		{"0", nil, false},
		{"-1", nil, false},
		{"+1", nil, false},
		{"1.5", nil, false},
		{"Latest", nil, false},
		{"newest", nil, false},
		{"", nil, false},
		{" 2", nil, false},
		{"2 ", nil, false},
		{"0x10", nil, false},
	}
	for _, c := range cases {
		got, err := secretVersion(c.text)
		if (err == nil) != c.ok {
			t.Errorf("secretVersion(%q) error = %v, want ok = %v", c.text, err, c.ok)
			continue
		}
		if c.ok && got != c.want {
			t.Errorf("secretVersion(%q) = %#v (%T), want %#v (%T)", c.text, got, got, c.want, c.want)
		}
	}
}

func TestParseSecretFlag_EnvNameSecretAndVersion(t *testing.T) {
	cases := []struct {
		text, env, secret string
		version           any
		ok                bool
	}{
		{"DB=db-password", "DB", "db-password", "latest", true},
		{"DB=db-password:latest", "DB", "db-password", "latest", true},
		{"DB=db-password:3", "DB", "db-password", 3, true},
		{"DB=a:b:4", "DB", "a:b", 4, true},
		{"DB=db-password:0", "", "", nil, false},
		{"DB=db-password:x", "", "", nil, false},
		{"DB=db-password:", "", "", nil, false},
		{"DB=:3", "", "", nil, false},
		{"DB=", "", "", nil, false},
		{"=db", "", "", nil, false},
		{"DB", "", "", nil, false},
	}
	for _, c := range cases {
		env, secret, version, err := parseSecretFlag(c.text)
		if (err == nil) != c.ok {
			t.Errorf("parseSecretFlag(%q) error = %v, want ok = %v", c.text, err, c.ok)
			continue
		}
		if c.ok && (env != c.env || secret != c.secret || version != c.version) {
			t.Errorf("parseSecretFlag(%q) = %q %q %#v, want %q %q %#v", c.text, env, secret, version, c.env, c.secret, c.version)
		}
	}
}

func TestParseEnv_SplitsAtTheFirstEquals(t *testing.T) {
	key, value, err := parseEnv("FORMULA=a=b")
	if err != nil || key != "FORMULA" || value != "a=b" {
		t.Fatalf("parseEnv = %q %q %v", key, value, err)
	}
	key, value, err = parseEnv("EMPTY=")
	if err != nil || key != "EMPTY" || value != "" {
		t.Fatalf("parseEnv = %q %q %v", key, value, err)
	}
	for _, bad := range []string{"", "NOEQUALS", "=value"} {
		if _, _, err := parseEnv(bad); err == nil {
			t.Errorf("parseEnv(%q) succeeded", bad)
		}
	}
}

func TestParseSince_LengthsAndRfc3339(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	good := map[string]time.Time{
		"30s":                  now.Add(-30 * time.Second),
		"15m":                  now.Add(-15 * time.Minute),
		"1h":                   now.Add(-time.Hour),
		"24h":                  now.Add(-24 * time.Hour),
		"7d":                   now.Add(-7 * 24 * time.Hour),
		"2026-11-29T08:00:00Z": time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC),
	}
	for text, want := range good {
		got, err := parseSince(text, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v, want %v", text, got, err, want)
		}
	}
	for _, bad := range []string{"", "0m", "5", "5w", "-5m", "1.5h", "yesterday", "2026-11-29", "99999999999d", "2000000000d"} {
		if _, err := parseSince(bad, now); err == nil {
			t.Errorf("parseSince(%q) succeeded", bad)
		}
	}
}

func TestNewKeyValue_IsOvcfAnd43Base64urlCharacters_AndNeverRepeats(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		key, err := newKeyValue()
		if err != nil {
			t.Fatal(err)
		}
		if !keyShape.MatchString(key) || len(key) != 48 {
			t.Fatalf("key = %q", key)
		}
		if seen[key] {
			t.Fatalf("key %q made twice", key)
		}
		seen[key] = true
	}
}

func TestParseSince_LongerThanTheServersSevenDays_IsRefusedWithAClearError(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for _, text := range []string{"2000000000d", "8d", "169h", "10081m", "604801s"} {
		_, err := parseSince(text, now)
		if err == nil || !strings.Contains(err.Error(), "7 days") || !strings.Contains(err.Error(), text) {
			t.Errorf("parseSince(%q) err = %v, want one that names the 7 day window", text, err)
		}
	}
	for _, text := range []string{"604800s", "10080m", "168h", "7d"} {
		got, err := parseSince(text, now)
		if err != nil || !got.Equal(now.Add(-7*24*time.Hour)) {
			t.Errorf("parseSince(%q) = %v, %v, want exactly 7 days back", text, got, err)
		}
	}
}

func TestUploadVersion_DeadlineExceeded_IsNotSentAgain(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		time.Sleep(300 * time.Millisecond)
	}))
	defer server.Close()
	zip := filepath.Join(t.TempDir(), "code.zip")
	if err := os.WriteFile(zip, []byte("zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, err := newUploadBody(zip, 3, []byte(`{"runtime":"r"}`))
	if err != nil {
		t.Fatal(err)
	}
	deps := &command.Deps{
		HTTP:     http.DefaultClient,
		ApiToken: "ovc_test",
		Printer:  &output.Printer{Out: &strings.Builder{}, Err: &strings.Builder{}},
		Clock:    wait.Clock{Now: time.Now, Sleep: func(time.Duration) {}},
	}
	deps.Endpoints.Api = server.URL
	saved := uploadTimeout
	uploadTimeout = 50 * time.Millisecond
	defer func() { uploadTimeout = saved }()

	_, err = uploadVersion(t.Context(), deps, "fn", body)

	if err == nil {
		t.Fatalf("uploadVersion succeeded although the server answered after the upload deadline")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1: an upload that ran out of time must not be sent again", got)
	}
}
