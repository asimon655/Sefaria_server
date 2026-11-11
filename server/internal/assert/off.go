//go:build release

package assert

// On reports whether assertions are compiled in.
const On = false

// That does nothing in a release build.
func That(bool, string, ...any) {}
