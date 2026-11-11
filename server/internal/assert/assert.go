// Package assert holds debug assertions: checks of what the code assumes about
// its state and data, which should never fail. They run in tests and in normal
// builds, where a failed one panics with its message, and are compiled out of a
// release build (go build -tags release).
//
// An assertion states an invariant; it is not error handling. Bad input from a
// client or a damaged file is an error to return, not an assertion.
//
// That evaluates its arguments even when its check is cheap, so a check that
// costs something (a loop, a lookup) goes inside "if assert.On { … }": On is a
// constant, and the compiler drops the block from a release build.
package assert
