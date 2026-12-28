package seki_test

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	changelogRepoURL     = "https://github.com/otuschhoff/seki"
	changelogKeepACLLink = "https://keepachangelog.com/en/1.1.0/"
	changelogSemVerLink  = "https://semver.org/spec/v2.0.0.html"
	changelogDateLayout  = "2006-01-02"
	semverPartCount      = 3
)

type semVer struct {
	major int
	minor int
	patch int
}

type changelogRelease struct {
	version  string
	dateStr  string
	date     time.Time
	ver      semVer
	sections []changelogSection
}

type changelogSection struct {
	name    string
	bullets int
}

func changelogCategoryOrder(name string) (int, bool) {
	switch name {
	case "Added":
		return 0, true
	case "Changed":
		return 1, true
	case "Deprecated":
		return 2, true
	case "Removed":
		return 3, true
	case "Fixed":
		return 4, true
	case "Security":
		return 5, true
	default:
		return -1, false
	}
}

func parseSemVer(raw string) (semVer, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != semverPartCount {
		return semVer{}, fmt.Errorf("invalid semver %q: expected major.minor.patch", raw)
	}
	var nums [semverPartCount]int
	for i, p := range parts {
		if p == "" || (len(p) > 1 && p[0] == '0') {
			return semVer{}, fmt.Errorf("invalid semver component %q in %q", p, raw)
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return semVer{}, fmt.Errorf("invalid semver component %q in %q", p, raw)
		}
		nums[i] = n
	}
	return semVer{major: nums[0], minor: nums[1], patch: nums[2]}, nil
}

func compareSemVer(a, b semVer) int {
	if a.major != b.major {
		return a.major - b.major
	}
	if a.minor != b.minor {
		return a.minor - b.minor
	}
	return a.patch - b.patch
}

func parseReleaseHeading(line string) (changelogRelease, error) {
	rest := strings.TrimPrefix(line, "## ")
	if rest == "[Unreleased]" {
		return changelogRelease{version: "Unreleased"}, nil
	}
	left, dateStr, ok := strings.Cut(rest, " - ")
	if !ok || !strings.HasPrefix(left, "[") || !strings.HasSuffix(left, "]") {
		return changelogRelease{}, fmt.Errorf("malformed version heading %q", line)
	}
	verStr := strings.TrimSuffix(strings.TrimPrefix(left, "["), "]")
	sv, err := parseSemVer(verStr)
	if err != nil {
		return changelogRelease{}, fmt.Errorf("heading %q: %w", line, err)
	}
	dt, err := time.Parse(changelogDateLayout, dateStr)
	if err != nil {
		return changelogRelease{}, fmt.Errorf("heading %q has invalid ISO-8601 date %q: %w", line, dateStr, err)
	}
	return changelogRelease{version: verStr, dateStr: dateStr, date: dt, ver: sv}, nil
}

func parseLinkDef(line string) (string, string, bool) {
	if !strings.HasPrefix(line, "[") {
		return "", "", false
	}
	label, target, ok := strings.Cut(line[1:], "]: ")
	if !ok || label == "" || strings.TrimSpace(target) == "" {
		return "", "", false
	}
	return label, strings.TrimSpace(target), true
}

func checkMarkdownHygiene(raw string) []string {
	var errs []string
	if !strings.HasSuffix(raw, "\n") {
		errs = append(errs, "file must end with a trailing newline")
	}
	if strings.Contains(raw, "from `seki` to `seki`") {
		errs = append(errs, "contains redundant rebrand artifact 'from `seki` to `seki`'")
	}
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	for i, line := range lines {
		ln := i + 1
		if line != strings.TrimRight(line, " \t\r") {
			errs = append(errs, fmt.Sprintf("line %d: trailing whitespace", ln))
		}
		if strings.ContainsRune(line, '\t') {
			errs = append(errs, fmt.Sprintf("line %d: contains tab character", ln))
		}
		if i > 0 && line == "" && lines[i-1] == "" {
			errs = append(errs, fmt.Sprintf("line %d: consecutive blank lines", ln))
		}
	}
	return errs
}

func validateChangelogHeader(raw string) []string {
	var errs []string
	if !strings.HasPrefix(raw, "# Changelog\n") {
		errs = append(errs, "missing '# Changelog' H1 header on line 1")
	}
	if !strings.Contains(raw, changelogKeepACLLink) {
		errs = append(errs, "preamble missing Keep a Changelog 1.1.0 reference link")
	}
	if !strings.Contains(raw, changelogSemVerLink) {
		errs = append(errs, "preamble missing Semantic Versioning 2.0.0 reference link")
	}
	return errs
}

func parseChangelogStructure(raw string) ([]changelogRelease, map[string]string, []string) {
	var (
		releases []changelogRelease
		errs     []string
		links    = make(map[string]string)
	)
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	for i, line := range lines {
		ln := i + 1
		switch {
		case strings.HasPrefix(line, "## "):
			rel, err := parseReleaseHeading(line)
			if err != nil {
				errs = append(errs, fmt.Sprintf("line %d: %v", ln, err))
				continue
			}
			releases = append(releases, rel)
		case strings.HasPrefix(line, "### "):
			if len(releases) == 0 {
				errs = append(errs, fmt.Sprintf("line %d: subsection %q before any release heading", ln, line))
				continue
			}
			secName := strings.TrimPrefix(line, "### ")
			cur := &releases[len(releases)-1]
			cur.sections = append(cur.sections, changelogSection{name: secName})
		case strings.HasPrefix(line, "- "):
			if len(releases) > 0 {
				cur := &releases[len(releases)-1]
				if len(cur.sections) > 0 {
					cur.sections[len(cur.sections)-1].bullets++
				}
			}
		default:
			if label, target, ok := parseLinkDef(line); ok {
				if _, dup := links[label]; dup {
					errs = append(errs, fmt.Sprintf("line %d: duplicate link definition [%s]", ln, label))
				}
				links[label] = target
			}
		}
	}
	return releases, links, errs
}

func validateReleaseSections(rel changelogRelease) []string {
	var errs []string
	if len(rel.sections) == 0 {
		return []string{fmt.Sprintf("[%s]: release block has no subsections", rel.version)}
	}
	lastOrder := -1
	seen := make(map[string]struct{}, len(rel.sections))
	for _, sec := range rel.sections {
		ord, ok := changelogCategoryOrder(sec.name)
		if !ok {
			errs = append(errs, fmt.Sprintf("[%s]: non-standard subsection %q", rel.version, sec.name))
			continue
		}
		if _, dup := seen[sec.name]; dup {
			errs = append(errs, fmt.Sprintf("[%s]: duplicate subsection %q", rel.version, sec.name))
		}
		seen[sec.name] = struct{}{}
		if ord < lastOrder {
			errs = append(errs, fmt.Sprintf("[%s]: subsection %q out of Keep a Changelog canonical order", rel.version, sec.name))
		}
		lastOrder = ord
		if sec.bullets == 0 {
			errs = append(errs, fmt.Sprintf("[%s]: subsection %q has no bullet entries", rel.version, sec.name))
		}
	}
	return errs
}

func validateReleaseLinks(releases []changelogRelease, links map[string]string) []string {
	var errs []string
	expected := make(map[string]string, len(releases))
	for i, rel := range releases {
		var wantURL string
		switch {
		case rel.version == "Unreleased":
			if i+1 < len(releases) {
				wantURL = fmt.Sprintf("%s/compare/v%s...HEAD", changelogRepoURL, releases[i+1].version)
			}
		case i+1 < len(releases):
			wantURL = fmt.Sprintf("%s/compare/v%s...v%s", changelogRepoURL, releases[i+1].version, rel.version)
		default:
			wantURL = fmt.Sprintf("%s/releases/tag/v%s", changelogRepoURL, rel.version)
		}
		expected[rel.version] = wantURL
		got, ok := links[rel.version]
		if !ok {
			errs = append(errs, fmt.Sprintf("[%s]: missing bottom reference link definition", rel.version))
		} else if wantURL != "" && got != wantURL {
			errs = append(errs, fmt.Sprintf("[%s]: link %q != expected %q", rel.version, got, wantURL))
		}
	}
	for label := range links {
		if _, ok := expected[label]; !ok {
			errs = append(errs, fmt.Sprintf("[%s]: dangling reference link definition", label))
		}
	}
	return errs
}

func validateChangelogDocument(raw string) []string {
	var errs []string
	errs = append(errs, checkMarkdownHygiene(raw)...)
	errs = append(errs, validateChangelogHeader(raw)...)
	releases, links, parseErrs := parseChangelogStructure(raw)
	errs = append(errs, parseErrs...)
	if len(releases) < 2 {
		return append(errs, "expected [Unreleased] plus at least one versioned release")
	}
	if releases[0].version != "Unreleased" {
		errs = append(errs, fmt.Sprintf("first heading must be [Unreleased], got [%s]", releases[0].version))
	}

	seenVersions := make(map[string]struct{}, len(releases))
	for i, rel := range releases {
		if _, dup := seenVersions[rel.version]; dup {
			errs = append(errs, fmt.Sprintf("duplicate release heading [%s]", rel.version))
		}
		seenVersions[rel.version] = struct{}{}
		errs = append(errs, validateReleaseSections(rel)...)
		if i > 1 {
			prev := releases[i-1]
			if compareSemVer(prev.ver, rel.ver) <= 0 {
				errs = append(errs, fmt.Sprintf("versions not strictly descending: [%s] before [%s]", prev.version, rel.version))
			}
			if prev.date.Before(rel.date) {
				errs = append(errs, fmt.Sprintf("dates out of order: [%s] (%s) before [%s] (%s)", prev.version, prev.dateStr, rel.version, rel.dateStr))
			}
		}
	}
	errs = append(errs, validateReleaseLinks(releases, links)...)
	return errs
}

func TestChangelogKeepAChangelogConformity(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("CHANGELOG.md")
	if err != nil {
		t.Fatalf("read CHANGELOG.md: %v", err)
	}
	if errs := validateChangelogDocument(string(data)); len(errs) > 0 {
		t.Fatalf("CHANGELOG.md failed Keep a Changelog 1.1.0 / SemVer 2.0.0 conformity:\n- %s", strings.Join(errs, "\n- "))
	}
}

func TestChangelogValidatorRejectsMalformedInputs(t *testing.T) {
	t.Parallel()

	validDoc := "# Changelog\n\n" +
		"Format: [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and " +
		"[Semantic Versioning](https://semver.org/spec/v2.0.0.html).\n\n" +
		"## [Unreleased]\n\n### Added\n- Something new.\n\n" +
		"## [0.2.0] - 2026-12-20\n\n### Added\n- Feature.\n\n### Fixed\n- Bugfix.\n\n" +
		"## [0.1.0] - 2026-12-19\n\n### Added\n- Initial release.\n\n" +
		"[Unreleased]: https://github.com/otuschhoff/seki/compare/v0.2.0...HEAD\n" +
		"[0.2.0]: https://github.com/otuschhoff/seki/compare/v0.1.0...v0.2.0\n" +
		"[0.1.0]: https://github.com/otuschhoff/seki/releases/tag/v0.1.0\n"

	if errs := validateChangelogDocument(validDoc); len(errs) != 0 {
		t.Fatalf("expected valid fixture to pass, got %v", errs)
	}

	cases := []struct {
		name    string
		mutate  func(string) string
		wantSub string
	}{
		{
			name: "out-of-order subsections",
			mutate: func(s string) string {
				return strings.Replace(s, "### Added\n- Feature.\n\n### Fixed\n- Bugfix.", "### Fixed\n- Bugfix.\n\n### Added\n- Feature.", 1)
			},
			wantSub: "canonical order",
		},
		{
			name:    "non-standard category",
			mutate:  func(s string) string { return strings.Replace(s, "### Fixed", "### Misc", 1) },
			wantSub: "non-standard subsection",
		},
		{
			name:    "empty subsection",
			mutate:  func(s string) string { return strings.Replace(s, "### Fixed\n- Bugfix.", "### Fixed", 1) },
			wantSub: "no bullet entries",
		},
		{
			name: "missing reference link",
			mutate: func(s string) string {
				return strings.Replace(s, "[0.1.0]: https://github.com/otuschhoff/seki/releases/tag/v0.1.0\n", "", 1)
			},
			wantSub: "missing bottom reference link",
		},
		{
			name:    "broken compare target",
			mutate:  func(s string) string { return strings.Replace(s, "v0.1.0...v0.2.0", "v0.0.9...v0.2.0", 1) },
			wantSub: "!= expected",
		},
		{
			name:    "dangling reference link",
			mutate:  func(s string) string { return s + "[0.0.1]: https://github.com/otuschhoff/seki/releases/tag/v0.0.1\n" },
			wantSub: "dangling reference link",
		},
		{
			name:    "non-descending versions",
			mutate:  func(s string) string { return strings.Replace(s, "## [0.1.0]", "## [0.3.0]", 1) },
			wantSub: "strictly descending",
		},
		{
			name:    "inverted release dates",
			mutate:  func(s string) string { return strings.Replace(s, "2026-12-19", "2026-12-25", 1) },
			wantSub: "dates out of order",
		},
		{
			name:    "invalid calendar date",
			mutate:  func(s string) string { return strings.Replace(s, "2026-12-19", "2026-02-30", 1) },
			wantSub: "invalid ISO-8601 date",
		},
		{
			name:    "trailing whitespace",
			mutate:  func(s string) string { return strings.Replace(s, "- Feature.", "- Feature.   ", 1) },
			wantSub: "trailing whitespace",
		},
		{
			name:    "rebrand artifact",
			mutate:  func(s string) string { return strings.Replace(s, "- Bugfix.", "- Updated from `seki` to `seki`.", 1) },
			wantSub: "rebrand artifact",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			errs := validateChangelogDocument(tc.mutate(validDoc))
			joined := strings.Join(errs, "; ")
			if !strings.Contains(joined, tc.wantSub) {
				t.Fatalf("expected error containing %q, got %q", tc.wantSub, joined)
			}
		})
	}
}
