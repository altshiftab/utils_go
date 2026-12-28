package ssh

import (
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestResolveEndpoint(t *testing.T) {
	t.Setenv("USER", "me")
	const config = `
# A comment, and a line before any Host.
ServerAliveInterval 60

Host *
    IdentitiesOnly yes
    IdentityFile ~/.ssh/id_example.pub

Host media !media-old med?a-*
    HostName=192.0.2.7
    User "keeper"
    Port 8022
    ServerAliveCountMax = 5
    IdentityFile ~/.ssh/other
    User ignored

Match host media
    User matched

Host MEDIA-OLD
    ServerAliveInterval 5
`
	common := []string{"~/.ssh/id_example.pub"}
	testCases := []struct {
		name, config, alias string
		want                *Endpoint
	}{
		{"named", config, "media", &Endpoint{"192.0.2.7:8022", "keeper", append(common[:1:1], "~/.ssh/other"), true, time.Minute, 5}},
		{"by a pattern", config, "medea-2", &Endpoint{"192.0.2.7:8022", "keeper", append(common[:1:1], "~/.ssh/other"), true, time.Minute, 5}},
		{"negated, and the first value kept", config, "media-old", &Endpoint{"media-old:22", "me", common, true, time.Minute, 3}},
		{"not named", config, "elsewhere", &Endpoint{"elsewhere:22", "me", common, true, time.Minute, 3}},
		{"in quotes", "Host \"media\" \"backup one\" !\"media-old\"\nPort 2200\n", "media", &Endpoint{"media:2200", "me", nil, false, 0, 3}},
		{"nothing configured", "", "2001:db8::1", &Endpoint{"[2001:db8::1]:22", "me", nil, false, 0, 3}},
		{"values that are not numbers", "ServerAliveInterval often\nServerAliveCountMax -1", "a", &Endpoint{"a:22", "me", nil, false, 0, 3}},
	}
	for _, testCase := range testCases { //nolint:paralleltest // The environment is set.
		t.Run(testCase.name, func(t *testing.T) {
			got, err := ResolveEndpoint(strings.NewReader(testCase.config), testCase.alias)
			if err != nil || !reflect.DeepEqual(got, testCase.want) {
				t.Fatalf("ResolveEndpoint() = %+v, %v, want %+v", got, err, testCase.want)
			}
		})
	}
}

func TestResolveEndpointRefusesWhatIsNotAConfig(t *testing.T) {
	t.Parallel()
	if got, err := ResolveEndpoint(strings.NewReader(strings.Repeat("x", 1<<20)), "a"); err == nil {
		t.Fatalf("ResolveEndpoint() = %+v", got)
	}
}

func TestResolveEndpointRefusesNoAlias(t *testing.T) {
	t.Parallel()
	if got, err := ResolveEndpoint(strings.NewReader("Host *\nPort 2200\n"), ""); err == nil {
		t.Fatalf("ResolveEndpoint() = %+v", got)
	}
}

func TestResolveEndpointWithoutAUserInTheEnvironment(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	t.Setenv("USER", "")
	if got, err := ResolveEndpoint(strings.NewReader(""), "a"); err != nil || got.User != current.Username {
		t.Fatalf("ResolveEndpoint() = %+v, %v", got, err)
	}
}

func TestLoadEndpoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USER", "me")
	if got, err := LoadEndpoint("media"); err != nil || got.Address != "media:22" {
		t.Fatalf("without a config: %+v, %v", got, err)
	}
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte("Host media\nPort 2200\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadEndpoint("media"); err != nil || got.Address != "media:2200" {
		t.Fatalf("with a config: %+v, %v", got, err)
	}
}

func TestWildcardMatch(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		pattern, name string
		want          bool
	}{
		{"*", "", true}, {"*", "abc", true}, {"a*c", "abbc", true}, {"a*c", "abcd", false}, {"a?c", "abc", true},
		{"a?c", "ac", false}, {"*b*b", "abab", true}, {"abc", "abc", true}, {"ab", "abc", false}, {"abc*", "abc", true}, {"", "a", false},
	}
	for _, testCase := range testCases {
		t.Run(testCase.pattern+" on "+testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := wildcardMatch(testCase.pattern, testCase.name); got != testCase.want {
				t.Fatalf("wildcardMatch() = %t", got)
			}
		})
	}
}
