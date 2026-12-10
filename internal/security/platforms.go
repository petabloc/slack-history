package security

import (
	"regexp"
	"sort"
)

// platformPatterns maps each platform the company supports to a matcher.
// Network-device vendors are intentionally absent (devices are not managed here).
var platformPatterns = map[string]*regexp.Regexp{
	"Linux":   regexp.MustCompile(`(?i)linux kernel|in the linux|\bglibc\b|\bopenssh\b|\bsudo\b|\bsystemd\b|\bpolkit\b|\bnetfilter\b|\bubuntu\b|red hat|\bdebian\b`),
	"Windows": regexp.MustCompile(`(?i)\bwindows\b|\biis\b|internet information|exchange (server|online)|\bsharepoint\b|active directory`),
	".NET":    regexp.MustCompile(`(?i)\.net\b|asp\.net|\bdotnet\b|\bnuget\b`),
	"Python":  regexp.MustCompile(`(?i)\bpython\b|\bcpython\b|\bpip\b|\bpypi\b|\bdjango\b|\bflask\b`),
	"Azure":   regexp.MustCompile(`(?i)\bazure\b|\bentra\b`),
	"AWS":     regexp.MustCompile(`(?i)\baws\b|amazon web services|amazon (ec2|s3|eks|ecs|lambda)|\bawslabs\b|aws labs`),
	"Node.js": regexp.MustCompile(`(?i)\bnode\.?js\b|\bnpm\b|express\.js|\bnext\.js\b`),
	"React":   regexp.MustCompile(`(?i)\breact\b|react server components|\bnext\.js\b|react-server`),
}

// text encodings such as "Windows-1252" are not the Windows platform.
var codepage = regexp.MustCompile(`(?i)windows-\d+`)

// azureLinux matches Microsoft's Azure Linux / Mariner distro: it is Linux,
// not the Azure platform.
var azureLinux = regexp.MustCompile(`(?i)azure linux|cbl-?mariner`)

// MatchPlatforms returns the supported platforms mentioned in text.
func MatchPlatforms(text string) []string {
	text = codepage.ReplaceAllString(text, "")
	text = azureLinux.ReplaceAllString(text, "linux")
	var out []string
	for name, re := range platformPatterns {
		if re.MatchString(text) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
