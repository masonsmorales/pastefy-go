package resp

import (
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// TestVisibleOriginal: a fork names its original only when the original is Public, or to the original's owner and
// admins; never when the original is gone.
func TestVisibleOriginal(t *testing.T) {
	a := testapp.New(t, nil)
	owner := testapp.User(t, a, "owner001", "owner")
	other := testapp.User(t, a, "other001", "other")
	admin := testapp.User(t, a, "admin001", "admin")
	admin.Type = store.Ptr(store.UserTypeAdmin)
	for key, vis := range map[string]string{"pub00001": store.VisibilityPublic, "unl00001": store.VisibilityUnlisted, "prv00001": store.VisibilityPrivate} {
		p := testapp.Paste(t, a, key, "t", "c", owner)
		p.Visibility = store.Ptr(vis)
		if err := a.Store.UpdatePasteRow(p); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		original string
		viewer   *store.User
		shown    bool
	}{
		{"pub00001", nil, true},
		{"pub00001", other, true},
		{"unl00001", nil, false},
		{"unl00001", other, false},
		{"unl00001", owner, true},
		{"unl00001", admin, true},
		{"prv00001", other, false},
		{"prv00001", owner, true},
		{"prv00001", admin, true},
		{"missing1", owner, false},
		{"missing1", admin, false},
	}
	for _, c := range cases {
		key := c.original
		got := VisibleOriginal(a, &key, c.viewer)
		if (got != nil) != c.shown || got != nil && *got != key {
			t.Errorf("%s for %v: %v, want shown=%v", key, c.viewer, got, c.shown)
		}
	}
	if VisibleOriginal(a, nil, admin) != nil {
		t.Error("no original")
	}
	// NewPaste uses it for the viewer it is given
	fork := testapp.Paste(t, a, "fork0001", "fork", "c", other)
	fork.ForkedFrom = store.Ptr("unl00001")
	if NewPaste(a, fork, nil, false, false).ForkedFrom != nil || NewPaste(a, fork, owner, false, false).ForkedFrom == nil {
		t.Error("NewPaste doesn't hide the Unlisted original from others")
	}
}
