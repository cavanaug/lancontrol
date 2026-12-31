package arubainstant

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func deleteChangeSet() []changeset.Operation[wireless.Mutation] {
	return []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: wireless.Mutation{Version: 1, Operation: wireless.DeleteWLAN, SSID: writeSSID}}}
}

func TestArubaSessionDeletesManagedWLAN(t *testing.T) {
	ap, f := writeAP(t, "5.0")
	ops := deleteChangeSet()
	preview, err := ap.PreviewChangeSet(t.Context(), ops)
	if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "planned" || preview.Steps[0].Before == nil || preview.Steps[0].After != nil || len(f.writes) != 0 {
		t.Fatalf("expected a read-only removal preview: %+v, %v", preview.Steps, err)
	}
	result, err := ap.CommitChangeSet(t.Context(), ops, &preview)
	want := []string{"configure terminal", "no wlan ssid-profile " + f.profile, "exit"}
	if err != nil || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "verified" || f.band != "" || f.commits != 1 || !slices.Equal(f.writes, want) {
		t.Fatalf("expected exactly one verified native delete: %+v, %v", result, err)
	}
	preview, err = ap.PreviewChangeSet(t.Context(), ops)
	if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "unchanged" || preview.Steps[0].Before != nil || preview.Steps[0].After != nil {
		t.Fatalf("expected verified absence in preview: %+v, %v", preview.Steps, err)
	}
	result, err = ap.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "unchanged" || f.commits != 1 || !slices.Equal(f.writes, want) {
		t.Fatalf("expected no writes on reapply: %+v, %v", result, err)
	}
}

func TestArubaSessionDeleteCannotCommitStalePreview(t *testing.T) {
	for _, name := range []string{"target appeared", "target disappeared", "last secured WLAN", "changed intent"} {
		t.Run(name, func(t *testing.T) {
			ap, f := writeAP(t, "5.0")
			ops := deleteChangeSet()
			if name == "target appeared" {
				f.band = ""
			}
			preview, err := ap.PreviewChangeSet(t.Context(), ops)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "target appeared":
				f.band = "5.0"
			case "target disappeared":
				f.band = ""
			case "last secured WLAN":
				f.networks = strings.Split(f.networks, "\nsecure")[0]
				f.bss = strings.Split(f.bss, "\n02:00:00:00:01:01")[0] + "\nNum APs:0\nNum Associations:0"
			case "changed intent":
				ops = bandChangeSet()
			}
			result, err := ap.CommitChangeSet(t.Context(), ops, &preview)
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != "conflict" || result.Attempted || len(f.writes) != 0 || f.commits != 0 {
				t.Fatalf("unsafe delete reached native staging: %+v, %v", result, err)
			}
		})
	}
}
