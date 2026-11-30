package storage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// withAvatar adds one saved picture for user to a snapshot being saved.
func withAvatar(v pluginapi.Snapshot, user string, picture []byte) pluginapi.Snapshot {
	v.Documents = nil
	b := BytesBlob(picture)
	blobs := map[string]pluginapi.Blob{}
	for p, old := range v.Blobs {
		blobs[p] = old
	}
	blobs[avatarPath(b.SHA256)] = b
	v.Blobs = blobs
	v.Manifest.Avatars = append(append([]pluginapi.Avatar{}, v.Manifest.Avatars...), pluginapi.Avatar{User: user, Path: avatarPath(b.SHA256), SHA256: b.SHA256})
	return v
}

func avatarFiles(t *testing.T, s *Folder) []string {
	t.Helper()
	target, e := s.target(key)
	if e != nil {
		t.Fatal(e)
	}
	names, _ := filepath.Glob(filepath.Join(s.path, target, "avatars", "*"))
	return names
}

// Pictures are kept with the thread, read back verified, and never by
// themselves make a new generation of it.
func TestAvatarsAreSavedButNeverChangeAThread(t *testing.T) {
	s, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	base := fixture(t)
	base.Documents = nil
	v := withAvatar(base, "UOWNER", []byte("picture one"))
	v = withAvatar(v, "UMENTION", []byte("picture one")) // the same picture is stored once
	if changed, e := s.Save(ctx, key, v); e != nil || !changed {
		t.Fatal(changed, e)
	}
	got, e := s.Read(ctx, key)
	if e != nil || len(got.Manifest.Avatars) != 2 || len(avatarFiles(t, s)) != 1 {
		t.Fatalf("%v %+v %v", e, got.Manifest.Avatars, avatarFiles(t, s))
	}
	// A new picture alone is not a change, and nothing is rewritten.
	if changed, e := s.Save(ctx, key, withAvatar(base, "UOWNER", []byte("picture two"))); e != nil || changed {
		t.Fatal("picture alone saved a generation", changed, e)
	}
	// The same thread without pictures (they could not be fetched) is not a
	// change either, and keeps the pictures it has.
	if changed, e := s.Save(ctx, key, base); e != nil || changed {
		t.Fatal(changed, e)
	}
	if got, _ = s.Read(ctx, key); len(got.Manifest.Avatars) != 2 {
		t.Fatal("pictures lost", got.Manifest.Avatars)
	}
	// When the thread changes, the fresh picture replaces the old one and
	// a picture nobody uses any more is dropped.
	edited := withAvatar(base, "UOWNER", []byte("picture two"))
	edited.Messages, _ = cloneMessages(edited.Messages)
	edited.Messages[0]["text"] = "edited root"
	if changed, e := s.Save(ctx, key, edited); e != nil || !changed {
		t.Fatal(changed, e)
	}
	got, e = s.Read(ctx, key)
	if e != nil || len(got.Manifest.Avatars) != 2 || len(avatarFiles(t, s)) != 2 {
		t.Fatalf("%v %+v %v", e, got.Manifest.Avatars, avatarFiles(t, s))
	}
	for _, a := range got.Manifest.Avatars {
		want := BytesBlob([]byte(map[string]string{"UOWNER": "picture two", "UMENTION": "picture one"}[a.User])).SHA256
		if a.SHA256 != want {
			t.Fatalf("%s kept %s", a.User, a.SHA256)
		}
	}
}

func TestAvatarIntegrity(t *testing.T) {
	v := withAvatar(fixture(t), "UOWNER", []byte("picture"))
	v, e := Prepare(v)
	if e != nil {
		t.Fatal(e)
	}
	if e = Validate(key, v); e != nil {
		t.Fatal(e)
	}
	a := v.Manifest.Avatars[0]
	for name, broken := range map[string]func(pluginapi.Snapshot) pluginapi.Snapshot{
		"wrong path": func(v pluginapi.Snapshot) pluginapi.Snapshot {
			v.Manifest.Avatars = []pluginapi.Avatar{{User: a.User, Path: "avatars/x.img", SHA256: a.SHA256}}
			return v
		},
		"two pictures for one user": func(v pluginapi.Snapshot) pluginapi.Snapshot {
			v.Manifest.Avatars = []pluginapi.Avatar{a, a}
			return v
		},
		"bad user": func(v pluginapi.Snapshot) pluginapi.Snapshot {
			v.Manifest.Avatars = []pluginapi.Avatar{{User: "../x", Path: a.Path, SHA256: a.SHA256}}
			return v
		},
		"unlisted blob": func(v pluginapi.Snapshot) pluginapi.Snapshot {
			v.Manifest.Avatars = nil
			return v
		},
	} {
		b := broken(v)
		b, e := Prepare(b)
		if e == nil {
			e = Validate(key, b)
		}
		if e == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// An oversized picture on disk is refused when read.
	s, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if _, e = s.Save(ctx, key, withAvatar(fixture(t), "UOWNER", []byte("picture"))); e != nil {
		t.Fatal(e)
	}
	files := avatarFiles(t, s)
	if len(files) != 1 {
		t.Fatal(files)
	}
	if e = os.WriteFile(files[0], make([]byte, MaxAvatar+1), 0o600); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Read(ctx, key); e == nil {
		t.Fatal("oversized picture read")
	}
}
