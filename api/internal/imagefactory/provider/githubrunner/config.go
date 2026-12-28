// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package githubrunner

import (
	"fmt"
	"net/url"
	"strings"
)

// Secret environment variables (provider.Meta.SecretEnv). The chart sets
// both from imageFactory.ghDispatcher.appCredentials (or from
// imageFactory.providerSecretEnv); they are never read from config.
const (
	AppIDEnv      = "LLMSAFESPACES_IMAGE_FACTORY_APP_ID"
	PrivateKeyEnv = "LLMSAFESPACES_IMAGE_FACTORY_APP_PRIVATE_KEY"
)

// Defaults: today's values (api/internal/app/app.go before S3, and the
// dispatcher's ref default).
const (
	DefaultImageRepo = "ghcr.io/lenaxia/llmsafespaces-images/ws"
	defaultRef       = "main"
)

// config is the imageFactory.providers.github-runner subtree.
type config struct {
	Owner      string // repository owner of the build workflow (required)
	Repo       string // repository holding the build workflow (required)
	WorkflowID string // workflow file name or id, e.g. "image-build.yml" (required)
	Ref        string // git ref to dispatch against (default "main")
	// ImageRepo is where the workflow pushes: "<host>/<path>", no tag.
	// It must equal the workflow's IMAGE_NAME (default
	// ghcr.io/lenaxia/llmsafespaces-images/ws).
	ImageRepo string
	// CallbackURL, when set, overrides the core's callback base URL sent
	// to the workflow as callback_url (the workflow appends
	// /builds/<id>/callback).
	CallbackURL string
	// APIBaseURL is the GitHub API origin (default https://api.github.com;
	// set for GitHub Enterprise Server). Must be https.
	APIBaseURL string

	// Secrets, from the environment only.
	appID      string
	privateKey string
}

// configKeys maps lower-cased raw keys (Viper lower-cases) to fields.
var configKeys = map[string]func(c *config) *string{
	"owner":       func(c *config) *string { return &c.Owner },
	"repo":        func(c *config) *string { return &c.Repo },
	"workflowid":  func(c *config) *string { return &c.WorkflowID },
	"ref":         func(c *config) *string { return &c.Ref },
	"imagerepo":   func(c *config) *string { return &c.ImageRepo },
	"callbackurl": func(c *config) *string { return &c.CallbackURL },
	"apibaseurl":  func(c *config) *string { return &c.APIBaseURL },
}

// decodeConfig decodes raw strictly: keys match case-insensitively,
// unknown keys and non-string values are rejected.
func decodeConfig(raw map[string]any) (config, error) {
	var c config
	for k, v := range raw {
		field, ok := configKeys[strings.ToLower(k)]
		if !ok {
			return config{}, fmt.Errorf("unknown key %q", k)
		}
		s, ok := v.(string)
		if !ok {
			return config{}, fmt.Errorf("%s: want a string, got %T", k, v)
		}
		*field(&c) = strings.TrimSpace(s)
	}
	return c, nil
}

func (c *config) applyDefaults() {
	if c.Ref == "" {
		c.Ref = defaultRef
	}
	if c.ImageRepo == "" {
		c.ImageRepo = DefaultImageRepo
	}
	if c.APIBaseURL == "" {
		c.APIBaseURL = defaultAPIBase
	}
}

// validate checks a defaulted config. Messages never include a secret.
func (c config) validate() error {
	switch {
	case c.Owner == "":
		return fmt.Errorf("owner is required")
	case c.Repo == "":
		return fmt.Errorf("repo is required")
	case c.WorkflowID == "":
		return fmt.Errorf("workflowId is required")
	case !validRepository(c.ImageRepo):
		return fmt.Errorf("imageRepo %q must be <host>/<path> without scheme, tag or digest", c.ImageRepo)
	}
	if u, err := url.Parse(c.APIBaseURL); err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("apiBaseURL %q must be an https URL", c.APIBaseURL)
	}
	if c.appID == "" || c.privateKey == "" {
		return fmt.Errorf("GitHub App credentials are not set (%s and %s)", AppIDEnv, PrivateKeyEnv)
	}
	return nil
}

// validRepository: "<host>/<path>", no scheme, tag, digest or spaces. The
// pull ref must contain '/' (controller runtime_resolver).
func validRepository(r string) bool {
	i := strings.LastIndex(r, "/")
	return i > 0 && i < len(r)-1 && !strings.Contains(r, "://") &&
		!strings.ContainsAny(r, "@ ") && !strings.Contains(r[i:], ":")
}
