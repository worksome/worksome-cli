package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const hostsFile = "hosts.yaml"

// HostsPathHint is the hosts file location as shown to users.
const HostsPathHint = "~/" + configDir + "/" + hostsFile

// Host pairs a GraphQL API host with the app host that serves its OAuth.
type Host struct {
	API string `yaml:"api"`
	App string `yaml:"app"`
}

// LoadHosts reads the optional ~/.worksome/hosts.yaml; a missing file or home directory means no extra hosts.
func LoadHosts() ([]Host, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil
	}
	return LoadHostsFrom(filepath.Join(home, configDir, hostsFile))
}

// LoadHostsFrom reads a hosts file at path; a missing file means no extra hosts.
func LoadHostsFrom(path string) ([]Host, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading hosts file: %w", err)
	}
	var f struct {
		Hosts []Host `yaml:"hosts"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parsing hosts file %s: %w", path, err)
	}
	for i, h := range f.Hosts {
		if err := validateHost(h); err != nil {
			return nil, fmt.Errorf("parsing hosts file %s: entry %d %w", path, i+1, err)
		}
	}
	return f.Hosts, nil
}

func validateHost(h Host) error {
	if !isBareHost(h.API) || !isBareHost(h.App) {
		return errors.New("needs an api and an app host name, without scheme, port or path")
	}
	apiWild, appWild := strings.Contains(h.API, "*"), strings.Contains(h.App, "*")
	if apiWild != appWild {
		return errors.New("must use * in both api and app, or in neither")
	}
	if apiWild && (!isPattern(h.API) || !isPattern(h.App)) {
		return errors.New("may use * only once, at the start of the first label, followed by a domain")
	}
	return nil
}

func isPattern(p string) bool {
	label, domain, ok := strings.Cut(p, ".")
	return ok && domain != "" && strings.HasPrefix(label, "*") && strings.Count(p, "*") == 1
}

// AppHostFor returns the app host for host, compared case-insensitively; an exact entry wins over a wildcard.
func AppHostFor(hosts []Host, host string) (string, bool) {
	for _, h := range hosts {
		if !strings.Contains(h.API, "*") && (strings.EqualFold(h.API, host) || strings.EqualFold(h.App, host)) {
			return strings.ToLower(h.App), true
		}
	}
	for _, h := range hosts {
		if !strings.Contains(h.API, "*") {
			continue
		}
		// A host shaped like the api pattern is never taken as an app host, so "-api.<domain>" is refused.
		if name, shaped := matchPattern(h.API, host); shaped {
			if name == "" {
				continue
			}
			return strings.ToLower(strings.Replace(h.App, "*", name, 1)), true
		}
		if name, _ := matchPattern(h.App, host); name != "" {
			return strings.ToLower(host), true
		}
	}
	return "", false
}

// matchPattern returns what * matched in host's first label; shaped reports whether host fits the pattern around *.
func matchPattern(pattern, host string) (name string, shaped bool) {
	pattern, host = strings.ToLower(pattern), strings.ToLower(host)
	pLabel, pDomain, _ := strings.Cut(pattern, ".")
	label, domain, ok := strings.Cut(host, ".")
	suffix := strings.TrimPrefix(pLabel, "*")
	if !ok || domain != pDomain || !strings.HasSuffix(label, suffix) {
		return "", false
	}
	return strings.TrimSuffix(label, suffix), true
}

func isBareHost(h string) bool {
	return h != "" && !strings.ContainsAny(h, "/:@ ")
}
