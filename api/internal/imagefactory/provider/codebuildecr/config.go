// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// DefaultMaxInFlight is maxInFlight's default (design §5.9).
const DefaultMaxInFlight = 10

// config is the imageFactory.providers.codebuild-ecr subtree (design
// §5.10). Every value comes from config; the provider declares no secret
// environment variables: credentials are the pod's IRSA web identity,
// resolved by the AWS SDK's default chain.
type config struct {
	// Region is the AWS region of the project, bucket, repository and
	// log group (required).
	Region string
	// ProjectName is the CDK-owned CodeBuild project (required).
	ProjectName string
	// Repository is the ECR repository URI the batch pushes to:
	// "<acct>.dkr.ecr.<region>.amazonaws.com/<name>", no tag (required).
	Repository string
	// ContextBucket is the S3 bucket build contexts are written to under
	// contexts/ (required).
	ContextBucket string
	// LogGroup is the project's CloudWatch Logs group (optional). Log
	// tails are read from the group each task build reports; when set,
	// a task reporting another group is not read.
	LogGroup string
	// MaxInFlight is the documented concurrency cap (default 10, §5.9).
	MaxInFlight int
	// RoleArn, when set, is assumed on top of the pod identity (§3.7).
	RoleArn string
	// BaseMirror maps upstream base repositories to their ECR mirrors
	// (optional, story S7; mirror.go). Empty = every build pulls its base
	// from upstream, as before.
	BaseMirror []mirrorRule

	// derived from Repository
	registryID     string // the 12-digit account id
	repositoryName string // the path, e.g. "llmsafespaces/ws"
}

var (
	regionPattern  = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)
	projectPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{1,254}$`)
	// ecrRepoPattern is a private ECR repository URI (no scheme, tag or
	// digest). Group 1 = account, 2 = region, 3 = repository name.
	ecrRepoPattern = regexp.MustCompile(`^([0-9]{12})\.dkr\.ecr\.([a-z0-9-]+)\.amazonaws\.com(?:\.cn)?/([a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*)$`)
	bucketPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	logGroupRe     = regexp.MustCompile(`^[A-Za-z0-9._/#-]{1,512}$`)
	roleArnPattern = regexp.MustCompile(`^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$`)
)

// stringKeys maps lower-cased raw keys (Viper lower-cases) to fields.
var stringKeys = map[string]func(c *config) *string{
	"region":        func(c *config) *string { return &c.Region },
	"projectname":   func(c *config) *string { return &c.ProjectName },
	"repository":    func(c *config) *string { return &c.Repository },
	"contextbucket": func(c *config) *string { return &c.ContextBucket },
	"loggroup":      func(c *config) *string { return &c.LogGroup },
	"rolearn":       func(c *config) *string { return &c.RoleArn },
}

// decodeConfig decodes raw strictly: keys match case-insensitively and
// unknown keys or wrongly typed values are rejected.
func decodeConfig(raw map[string]any) (config, error) {
	c := config{MaxInFlight: DefaultMaxInFlight}
	for k, v := range raw {
		lk := strings.ToLower(k)
		if lk == "basemirror" {
			rules, err := decodeBaseMirror(v)
			if err != nil {
				return config{}, fmt.Errorf("baseMirror: %w", err)
			}
			c.BaseMirror = rules
			continue
		}
		if lk == "maxinflight" {
			n, err := toInt(v)
			if err != nil {
				return config{}, fmt.Errorf("maxInFlight: %w", err)
			}
			c.MaxInFlight = n
			continue
		}
		field, ok := stringKeys[lk]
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

// toInt accepts the integer shapes YAML/Viper produce.
func toInt(v any) (int, error) {
	switch n := v.(type) {
	case int:
		return n, nil
	case int32:
		return int(n), nil
	case int64:
		return int(n), nil
	case uint:
		return int(n), nil //nolint:gosec // bounded by validate
	case uint64:
		if n > math.MaxInt32 {
			return 0, fmt.Errorf("%d is too large", n)
		}
		return int(n), nil
	case float64:
		if n != math.Trunc(n) || math.Abs(n) > math.MaxInt32 {
			return 0, fmt.Errorf("want an integer, got %v", n)
		}
		return int(n), nil
	case string:
		i, err := strconv.Atoi(strings.TrimSpace(n))
		if err != nil {
			return 0, fmt.Errorf("want an integer, got %q", n)
		}
		return i, nil
	default:
		return 0, fmt.Errorf("want an integer, got %T", v)
	}
}

// validate checks the config and derives the registry fields.
func (c *config) validate() error {
	switch {
	case c.Region == "":
		return fmt.Errorf("region is required")
	case !regionPattern.MatchString(c.Region):
		return fmt.Errorf("region %q is not an AWS region name", c.Region)
	case c.ProjectName == "":
		return fmt.Errorf("projectName is required")
	case !projectPattern.MatchString(c.ProjectName):
		return fmt.Errorf("projectName %q is not a CodeBuild project name", c.ProjectName)
	case c.Repository == "":
		return fmt.Errorf("repository is required")
	case c.ContextBucket == "":
		return fmt.Errorf("contextBucket is required")
	case !bucketPattern.MatchString(c.ContextBucket) || strings.Contains(c.ContextBucket, ".."):
		return fmt.Errorf("contextBucket %q is not an S3 bucket name (no s3:// prefix, no path)", c.ContextBucket)
	case c.LogGroup != "" && !logGroupRe.MatchString(c.LogGroup):
		return fmt.Errorf("logGroup %q is not a CloudWatch Logs group name", c.LogGroup)
	case c.MaxInFlight < 1:
		return fmt.Errorf("maxInFlight must be at least 1, got %d", c.MaxInFlight)
	case c.RoleArn != "" && !roleArnPattern.MatchString(c.RoleArn):
		return fmt.Errorf("roleArn %q is not an IAM role ARN", c.RoleArn)
	}
	m := ecrRepoPattern.FindStringSubmatch(c.Repository)
	if m == nil {
		return fmt.Errorf("repository %q must be a private ECR repository URI <account>.dkr.ecr.<region>.amazonaws.com/<name>, without scheme, tag or digest", c.Repository)
	}
	if m[2] != c.Region {
		return fmt.Errorf("repository %q is in region %s, but region is %s", c.Repository, m[2], c.Region)
	}
	c.registryID, c.repositoryName = m[1], m[3]
	return c.validateBaseMirror()
}
