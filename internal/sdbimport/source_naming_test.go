package sdbimport

import "testing"

func TestSourceNameKeepsStashDBPlainAndTagsFansDB(t *testing.T) {
	stash := &Importer{Source: "stashdb.org"}
	if got := stash.sourceName("Cher"); got != "Cher" {
		t.Fatalf("StashDB name = %q, want Cher", got)
	}

	fans := &Importer{Source: "fansdb.cc"}
	if got := fans.sourceName("Cher"); got != "Cher [FansDB]" {
		t.Fatalf("FansDB name = %q, want Cher [FansDB]", got)
	}
	if got := fans.sourceName(""); got != "" {
		t.Fatalf("empty name = %q, want empty", got)
	}
}

func TestSourceDisambiguationGivesFansDBANonEmptyUniqueKey(t *testing.T) {
	stash := &Importer{Source: "stashdb.org"}
	if got := stash.sourceDisambiguation(nil); got != nil {
		t.Fatalf("StashDB disambiguation = %v, want nil", got)
	}

	fans := &Importer{Source: "fansdb.cc"}
	got := fans.sourceDisambiguation(nil)
	if got == nil || *got != "FansDB" {
		t.Fatalf("FansDB disambiguation = %v, want FansDB", got)
	}
	original := "1984"
	got = fans.sourceDisambiguation(&original)
	if got == nil || *got != "1984 [FansDB]" {
		t.Fatalf("FansDB disambiguation = %v, want 1984 [FansDB]", got)
	}
}
