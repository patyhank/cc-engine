package app

import (
	"testing"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

func TestSortedByRecentAndFilter(t *testing.T) {
	now := time.Now()
	ps := []model.Project{
		{ID: "a", Name: "alpha", Created: now.Add(-3 * time.Hour), Folders: []model.Folder{{Path: "C:\\work\\api"}}},
		{ID: "b", Name: "beta", Created: now.Add(-5 * time.Hour), LastOpened: now.Add(-time.Minute)},
		{ID: "c", Name: "Charlie", Created: now.Add(-9 * time.Hour)},
	}
	got := sortedByRecent(ps)
	if got[0].ID != "b" || got[1].ID != "a" || got[2].ID != "c" {
		t.Fatalf("order: %v %v %v", got[0].ID, got[1].ID, got[2].ID)
	}
	if ps[0].ID != "a" {
		t.Fatal("input mutated")
	}
	if f := filterProjects(ps, "WORK API"); len(f) != 1 || f[0].ID != "a" {
		t.Fatalf("path filter: %v", f)
	}
	if f := filterProjects(ps, "char"); len(f) != 1 || f[0].ID != "c" {
		t.Fatalf("name filter: %v", f)
	}
	if f := filterProjects(ps, "  "); len(f) != 3 {
		t.Fatal("blank filter should keep all")
	}
}

func TestAgo(t *testing.T) {
	now := time.Now()
	cases := map[time.Duration]string{30 * time.Second: "剛剛", 5 * time.Minute: "5 分鐘前", 3 * time.Hour: "3 小時前", 48 * time.Hour: "2 天前"}
	for d, want := range cases {
		if got := ago(now, now.Add(-d)); got != want {
			t.Errorf("%v: %q want %q", d, got, want)
		}
	}
	if ago(now, time.Time{}) != "尚未開啟" {
		t.Error("zero time")
	}
}
