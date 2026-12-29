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

type changelogLinkDef struct {
	label  string
	target string
	lineNo int
}

// hasRawHTMLTag reports whether line contains an unescaped `<...>` sequence
// outside inline backtick code spans, which GitHub Flavored Markdown would
// silently swallow as raw HTML.
func hasRawHTMLTag(line string) bool {
	inCode := false
	inTag := false
	for i := range len(line) {
		ch := line[i]
		if ch == '`' {
			inCode = !inCode
			inTag = false
			continue
		}
		if inCode {
			continue
		}
		switch ch {
		case '<':
			if i+1 < len(line) && line[i+1] != ' ' && line[i+1] != '\t' && line[i+1] != '>' {
				inTag = true
			}
		case '>':
			if inTag {
				return true
			}
		case ' ', '\t':
			// Allow prose comparisons like "< 10 >" without false positives.
			if inTag && i > 0 && line[i-1] == '<' {
				inTag = false
			}
		}
	}
	return false
}

func checkMarkdownHygiene(raw string, lines []string) []string {
	var errs []string
	if !strings.HasSuffix(raw, "\n") {
		errs = append(errs, "file must end with a trailing newline")
	}
	if strings.Contains(raw, "from `seki` to `seki`") {
		errs = append(errs, "contains redundant rebrand artifact 'from `seki` to `seki`'")
	}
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
		if strings.Count(line, "`")%2 != 0 {
			errs = append(errs, fmt.Sprintf("line %d: unbalanced backticks", ln))
		}
		if hasRawHTMLTag(line) {
			errs = append(errs, fmt.Sprintf("line %d: unescaped raw angle-bracket tag outside code span", ln))
		}
		errs = append(errs, checkHeadingSpacing(lines, i)...)
	}
	return errs
}

func checkHeadingSpacing(lines []string, idx int) []string {
	line := lines[idx]
	ln := idx + 1
	var errs []string
	if strings.HasPrefix(line, "#") && idx > 0 && lines[idx-1] != "" {
		errs = append(errs, fmt.Sprintf("line %d: missing blank line before heading %q", ln, line))
	}
	if strings.HasPrefix(line, "## ") && idx+1 < len(lines) && lines[idx+1] != "" {
		errs = append(errs, fmt.Sprintf("line %d: missing blank line after H2 heading %q", ln, line))
	}
	if strings.HasPrefix(line, "### ") && idx+1 < len(lines) && lines[idx+1] == "" {
		errs = append(errs, fmt.Sprintf("line %d: unexpected blank line after H3 heading %q", ln, line))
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

func parseChangelogStructure(lines []string) ([]changelogRelease, []changelogLinkDef, []string) {
	var (
		releases []changelogRelease
		links    []changelogLinkDef
		errs     []string
		seenLink = make(map[string]struct{})
	)
	for i, line := range lines {
		ln := i + 1
		switch {
		case strings.HasPrefix(line, "## "):
			if len(links) > 0 {
				errs = append(errs, fmt.Sprintf("line %d: release heading appears after reference link definitions", ln))
			}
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
			cur := &releases[len(releases)-1]
			cur.sections = append(cur.sections, changelogSection{name: strings.TrimPrefix(line, "### ")})
		case strings.HasPrefix(line, "- "):
			if len(releases) > 0 {
				cur := &releases[len(releases)-1]
				if len(cur.sections) > 0 {
					cur.sections[len(cur.sections)-1].bullets++
				}
			}
		default:
			if label, target, ok := parseLinkDef(line); ok {
				if _, dup := seenLink[label]; dup {
					errs = append(errs, fmt.Sprintf("line %d: duplicate link definition [%s]", ln, label))
				}
				seenLink[label] = struct{}{}
				links = append(links, changelogLinkDef{label: label, target: target, lineNo: ln})
			}
		}
	}
	return releases, links, errs
}

func validateReleaseSections(rel changelogRelease) []string {
	var errs []string
	if len(rel.sections) == 0 {
		// Keep a Changelog 1.1.0 permits an empty [Unreleased] block right after a release.
		if rel.version == "Unreleased" {
			return nil
		}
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

func validateReleaseLinks(releases []changelogRelease, links []changelogLinkDef, totalLines int) []string {
	var errs []string
	byLabel := make(map[string]string, len(links))
	for i, ld := range links {
		byLabel[ld.label] = ld.target
		if i > 0 && ld.lineNo != links[i-1].lineNo+1 {
			errs = append(errs, fmt.Sprintf("line %d: reference links must form one contiguous block at EOF", ld.lineNo))
		}
	}
	if len(links) > 0 && links[len(links)-1].lineNo != totalLines {
		errs = append(errs, fmt.Sprintf("last reference link at line %d must end on final line %d", links[len(links)-1].lineNo, totalLines))
	}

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
		got, ok := byLabel[rel.version]
		if !ok {
			errs = append(errs, fmt.Sprintf("[%s]: missing bottom reference link definition", rel.version))
		} else if wantURL != "" && got != wantURL {
			errs = append(errs, fmt.Sprintf("[%s]: link %q != expected %q", rel.version, got, wantURL))
		}
		if i < len(links) && links[i].label != rel.version {
			errs = append(errs, fmt.Sprintf("reference link order mismatch at index %d: got [%s], want [%s]", i, links[i].label, rel.version))
		}
	}
	for _, ld := range links {
		if _, ok := expected[ld.label]; !ok {
			errs = append(errs, fmt.Sprintf("[%s]: dangling reference link definition", ld.label))
		}
	}
	return errs
}

func validateChangelogDocument(raw string) []string {
	// Normalize CRLF from Windows git checkouts (core.autocrlf=true).
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	var errs []string
	errs = append(errs, checkMarkdownHygiene(raw, lines)...)
	errs = append(errs, validateChangelogHeader(raw)...)
	releases, links, parseErrs := parseChangelogStructure(lines)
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
	errs = append(errs, validateReleaseLinks(releases, links, len(lines))...)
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
	emptyUnreleasedDoc := strings.Replace(validDoc, "## [Unreleased]\n\n### Added\n- Something new.\n\n", "## [Unreleased]\n\n", 1)
	if errs := validateChangelogDocument(emptyUnreleasedDoc); len(errs) != 0 {
		t.Fatalf("expected empty [Unreleased] release fixture to pass, got %v", errs)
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
		{
			name:    "unbalanced backticks",
			mutate:  func(s string) string { return strings.Replace(s, "- Bugfix.", "- Fixed `broken code span.", 1) },
			wantSub: "unbalanced backticks",
		},
		{
			name:    "unescaped raw HTML tag outside code span",
			mutate:  func(s string) string { return strings.Replace(s, "- Bugfix.", "- Return <ACK> on success.", 1) },
			wantSub: "unescaped raw angle-bracket tag",
		},
		{
			name:    "blank line after H3 heading",
			mutate:  func(s string) string { return strings.Replace(s, "### Fixed\n- Bugfix.", "### Fixed\n\n- Bugfix.", 1) },
			wantSub: "unexpected blank line after H3",
		},
		{
			name: "scrambled reference link order",
			mutate: func(s string) string {
				return strings.Replace(s,
					"[0.2.0]: https://github.com/otuschhoff/seki/compare/v0.1.0...v0.2.0\n[0.1.0]: https://github.com/otuschhoff/seki/releases/tag/v0.1.0\n",
					"[0.1.0]: https://github.com/otuschhoff/seki/releases/tag/v0.1.0\n[0.2.0]: https://github.com/otuschhoff/seki/compare/v0.1.0...v0.2.0\n",
					1)
			},
			wantSub: "reference link order mismatch",
		},
		{
			name:    "leading zero semver component",
			mutate:  func(s string) string { return strings.Replace(s, "## [0.1.0]", "## [0.01.0]", 1) },
			wantSub: "invalid semver component",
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
