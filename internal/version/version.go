package version

import (
	"fmt"
	"strconv"
	"strings"
)

var (
	Version          = "0.1.0-dev"
	Commit           = ""
	BuildDate        = ""
	UpdateRepository = "nyaterminal/nyaterminal-desktop"
)

type BuildInfo struct {
	Version          string `json:"version"`
	Commit           string `json:"commit,omitempty"`
	BuildDate        string `json:"buildDate,omitempty"`
	UpdateRepository string `json:"updateRepository,omitempty"`
}

func Info() BuildInfo {
	return BuildInfo{
		Version:          Version,
		Commit:           Commit,
		BuildDate:        BuildDate,
		UpdateRepository: strings.TrimSpace(UpdateRepository),
	}
}

func String() string {
	parts := []string{Version}
	if strings.TrimSpace(Commit) != "" {
		parts = append(parts, "commit="+Commit)
	}
	if strings.TrimSpace(BuildDate) != "" {
		parts = append(parts, "built="+BuildDate)
	}
	if strings.TrimSpace(UpdateRepository) != "" {
		parts = append(parts, "updates="+strings.TrimSpace(UpdateRepository))
	}
	return strings.Join(parts, " ")
}

func Print(name string) string {
	return fmt.Sprintf("%s %s", name, String())
}

func IsVersionCommand(args []string) bool {
	return len(args) == 1 && (args[0] == "--version" || args[0] == "-version" || args[0] == "version")
}

func Compare(a, b string) int {
	aCore, aPre := splitVersion(a)
	bCore, bPre := splitVersion(b)
	for i := 0; i < len(aCore) || i < len(bCore); i++ {
		var av, bv int
		if i < len(aCore) {
			av = aCore[i]
		}
		if i < len(bCore) {
			bv = bCore[i]
		}
		if av < bv {
			return -1
		}
		if av > bv {
			return 1
		}
	}
	return comparePrerelease(aPre, bPre)
}

func splitVersion(value string) ([]int, string) {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "desktop-")
	value = strings.TrimPrefix(value, "server-")
	value = strings.TrimPrefix(value, "v")
	if idx := strings.IndexByte(value, '+'); idx >= 0 {
		value = value[:idx]
	}
	var prerelease string
	if idx := strings.IndexByte(value, '-'); idx >= 0 {
		prerelease = value[idx+1:]
		value = value[:idx]
	}
	raw := strings.Split(value, ".")
	out := make([]int, 0, len(raw))
	for _, part := range raw {
		n, _ := strconv.Atoi(part)
		out = append(out, n)
	}
	return out, prerelease
}

func comparePrerelease(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return 1
	}
	if b == "" {
		return -1
	}
	aParts := strings.Split(a, ".")
	bParts := strings.Split(b, ".")
	for i := 0; i < len(aParts) && i < len(bParts); i++ {
		if cmp := comparePrereleaseIdentifier(aParts[i], bParts[i]); cmp != 0 {
			return cmp
		}
	}
	if len(aParts) < len(bParts) {
		return -1
	}
	if len(aParts) > len(bParts) {
		return 1
	}
	return 0
}

func comparePrereleaseIdentifier(a, b string) int {
	if a == b {
		return 0
	}
	aNum := isASCIIUnsignedInt(a)
	bNum := isASCIIUnsignedInt(b)
	switch {
	case aNum && bNum:
		return compareNumericStrings(a, b)
	case aNum:
		return -1
	case bNum:
		return 1
	case a < b:
		return -1
	default:
		return 1
	}
}

func isASCIIUnsignedInt(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func compareNumericStrings(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
