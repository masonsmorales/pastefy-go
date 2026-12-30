package resp

import (
	"encoding/json"
	"testing"
)

func TestPasteTagsAlwaysWritten(t *testing.T) {
	cases := []struct {
		p    Paste
		want string
	}{
		{Paste{Exists: true, ID: "a"}, `{"exists":true,"id":"a","encrypted":false,"tags":[]}`},
		{Paste{Exists: true, ID: "a", Tags: []string{"x"}}, `{"exists":true,"id":"a","encrypted":false,"tags":["x"]}`},
		{Paste{Exists: true, ID: "a", FromIndex: true}, `{"exists":true,"id":"a","encrypted":false}`},
		{Paste{}, `{"exists":false,"encrypted":false}`},
	}
	for _, c := range cases {
		b, err := json.Marshal(&c.p)
		if err != nil || string(b) != c.want {
			t.Errorf("got %s (%v), want %s", b, err, c.want)
		}
	}
}

func TestFolderListsWrittenWhenFetched(t *testing.T) {
	f := Folder{Exists: true, Children: []*Folder{}, Pastes: []*Paste{}}
	b, _ := json.Marshal(f)
	if string(b) != `{"exists":true,"children":[],"pastes":[]}` {
		t.Errorf("got %s", b)
	}
	b, _ = json.Marshal(Folder{Exists: true})
	if string(b) != `{"exists":true}` {
		t.Errorf("got %s", b)
	}
}
