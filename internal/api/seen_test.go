package api

import (
	"testing"
	"time"
)

func TestSeenRemembersTheVersionBefore(t *testing.T) {
	at := func(commit, sum string) *Seen {
		return &Seen{Page: "p", Parts: map[string]string{"f": sum}, Commits: []Commit{{Repo: "r", Commit: commit}}}
	}
	v := func(commit string) string { return CodeVersion([]Commit{{Repo: "r", Commit: commit}}) }
	var all Reviews
	r := &all.Code
	apply := func(c ReviewChange) Seen {
		c.Kind = CodeKind
		c.Apply(&all, time.Now())
		return r.Seen["p"]
	}
	apply(ReviewChange{Seen: at("a", "1")})
	if _, ok := r.Seen["p"].Before(v("a")); ok {
		t.Fatal(r.Seen)
	}
	if one := apply(ReviewChange{Seen: at("b", "2")}); one.Was == nil || one.Was.Version() != v("a") {
		t.Fatalf("%+v", one)
	}
	if one := apply(ReviewChange{Seen: at("b", "2")}); one.Was == nil || one.Was.Version() != v("a") {
		t.Fatalf("%+v", one)
	}
	if one := apply(ReviewChange{Seen: at("c", "3")}); one.Was == nil || one.Was.Version() != v("b") || one.Was.Was != nil {
		t.Fatalf("%+v", one)
	}
	if one := apply(ReviewChange{NotSeen: "p"}); one.Version() != v("b") || one.Was != nil {
		t.Fatalf("%+v", one)
	}
	if apply(ReviewChange{NotSeen: "p"}); len(r.Seen) != 0 {
		t.Fatal(r.Seen)
	}
}
