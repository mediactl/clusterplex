package plexposters

// Rule says which poster requests are small: any whose box is no wider than
// MaxWidth, in the pixels asked for. A rule is a size and nothing else
// (clustarr's owner, 2026-11-28: "By size alone"): an image request names
// no platform to judge it by.
type Rule struct {
	MaxWidth int `mapstructure:"maxWidth"`
}

// Small reports whether r is small by any of rules.
func Small(r Request, rules []Rule) bool {
	if r.Width <= 0 {
		return false
	}
	for _, rule := range rules {
		if r.Width <= rule.MaxWidth {
			return true
		}
	}
	return false
}
