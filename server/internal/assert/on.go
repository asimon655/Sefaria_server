//go:build !release

package assert

import "fmt"

// On reports whether assertions are compiled in.
const On = true

// That panics with the formatted message when cond is false.
func That(cond bool, format string, args ...any) {
	if !cond {
		panic("assertion failed: " + fmt.Sprintf(format, args...))
	}
}
