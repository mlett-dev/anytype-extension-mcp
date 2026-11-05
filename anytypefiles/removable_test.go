package anytypefiles

import (
	"strings"
	"testing"
)

// heart refuses to delete its internal keys only in the second write RPC and
// only on objects that hold the key, so the refusal has to come first.
func TestCheckRemovable(t *testing.T) {
	for key, hint := range map[string]bool{"description": true, "name": true, "iconEmoji": true, "type": false, "creator": false, "isArchived": false} {
		err := checkRemovable(key, key)
		if err == nil {
			t.Fatalf("%s: null accepted, heart refuses to delete it", key)
		}
		msg := err.Error()
		if !strings.Contains(msg, "nothing was changed") {
			t.Fatalf("%s: message should say nothing changed: %s", key, msg)
		}
		// type takes no direct change at all and isArchived no "": a hint
		// there would only lead to the next error.
		if got := strings.Contains(msg, `set ""`); got != hint {
			t.Fatalf("%s: set \"\" hint %v, want %v: %s", key, got, hint, msg)
		}
	}
	for _, key := range []string{"done", "tag", "dueDate", "ownNotes"} {
		if err := checkRemovable(key, key); err != nil {
			t.Fatalf("%s: removable, but refused: %v", key, err)
		}
	}
}
