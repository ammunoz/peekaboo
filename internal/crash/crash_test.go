package crash

import "testing"

func TestFingerprintStable(t *testing.T) {
	frames := []string{
		"at GameServer._process (res://src/server.gd:123)",
		"at GameServer._physics_process (res://src/server.gd:42:7)",
		"at Node._tick (res://src/node.gd:9)",
		"at Main.run (res://main.gd:10)",
		"at SceneTree.process (res://scene.gd:20)",
		"at Extra.frame (res://extra.gd:99)",
	}
	a := Fingerprint("server", "TypeError", frames, "Index 42 out of bounds at /var/lib/game/room_7f3a9b.json")
	b := Fingerprint("SERVER", "typeerror", []string{
		"GameServer._process res://src/server.gd:999",
		"GameServer._physics_process res://src/server.gd:1",
		"Node._tick res://src/node.gd:2",
		"Main.run res://main.gd:3",
		"SceneTree.process res://scene.gd:4",
		"Extra.frame res://extra.gd:5",
	}, "Index 7 out of bounds at /tmp/other_0xdeadbeef.bin")
	if a != b {
		t.Fatalf("fingerprint not stable across volatile differences:\n%s\n%s", a, b)
	}
	if len(a) != 16 {
		t.Fatalf("fingerprint length = %d, want 16", len(a))
	}
}

func TestFingerprintDistinguishes(t *testing.T) {
	base := Fingerprint("server", "E", []string{"f a.gd:1", "g b.gd:2"}, "failed with 1")
	if base == Fingerprint("client", "E", []string{"f a.gd:1", "g b.gd:2"}, "failed with 1") {
		t.Fatal("scope must affect fingerprint")
	}
	if base == Fingerprint("server", "F", []string{"f a.gd:1", "g b.gd:2"}, "failed with 1") {
		t.Fatal("error type must affect fingerprint")
	}
	if base == Fingerprint("server", "E", []string{"f a.gd:1", "h b.gd:2"}, "failed with 1") {
		t.Fatal("frame function must affect fingerprint")
	}
	if base == Fingerprint("server", "E", []string{"f a.gd:1", "g b.gd:2"}, "different") {
		t.Fatal("message must affect fingerprint")
	}
}

func TestFrameLineNumbersIgnored(t *testing.T) {
	f1 := Fingerprint("server", "E", []string{"f a.gd:1", "g b.gd:2"}, "x")
	f2 := Fingerprint("server", "E", []string{"f a.gd:999", "g b.gd:10:3"}, "x")
	if f1 != f2 {
		t.Fatal("line numbers should be stripped")
	}
}

func TestTemplateMessage(t *testing.T) {
	got := TemplateMessage("Room 123 failed at 0xDEADBEEF in /tmp/foo/bar.gd after 5.5s")
	want := "Room <n> failed at <hex> in <path> after <n>s"
	if got != want {
		t.Fatalf("TemplateMessage = %q, want %q", got, want)
	}
}
