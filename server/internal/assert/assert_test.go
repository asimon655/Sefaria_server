package assert

import "testing"

func TestThat(t *testing.T) {
	That(true, "never shown")
	if !On {
		That(false, "ignored in a release build")
		return
	}
	defer func() {
		if r := recover(); r != "assertion failed: slot 3 of 2" {
			t.Errorf("recovered %v", r)
		}
	}()
	That(false, "slot %d of %d", 3, 2)
	t.Error("no panic")
}
