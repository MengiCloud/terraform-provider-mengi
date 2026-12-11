package surface

// additiveWhats are the Change.What values that only grow a surface: a new
// object, a new field, or an output that can now be read. Diff and compare in
// this package produce them; every other change removes, retypes or
// constrains something a working configuration can notice.
var additiveWhats = map[string]bool{
	"added":           true,
	"can now be read": true,
}

// Additive says whether a diff only grows the surface: every change adds an
// object, an optional argument or a readable output, and nothing is removed,
// retyped or made required. A regeneration pull request may merge by itself
// only when its schema diff is additive.
func Additive(changes []Change) bool {
	for _, c := range changes {
		if c.Breaking || !additiveWhats[c.What] {
			return false
		}
	}
	return true
}
