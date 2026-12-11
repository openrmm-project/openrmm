package protocol

import (
	"fmt"
	"reflect"
	"testing"
)

func TestNormalizeCVEs(t *testing.T) {
	got := NormalizeCVEs([]string{" cve-2026-1234 ", "CVE-2026-1234", "CVE-2025-1234567", "KB5030211",
		"CVE-26-1", "CVE-2026-12345678", "CVE-2026-1234; rm -rf /", "", "CVE-2024-0001"})
	want := []string{"CVE-2026-1234", "CVE-2025-1234567", "CVE-2024-0001"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizeCVEs = %v, want %v", got, want)
	}
	if NormalizeCVEs(nil) != nil || NormalizeCVEs([]string{"junk"}) != nil {
		t.Fatal("nothing valid must give nil")
	}
}

func TestNormalizeCVEsCapsTheList(t *testing.T) {
	var in []string
	for i := 0; i < MaxPatchCVEs+50; i++ {
		in = append(in, fmt.Sprintf("CVE-2026-%05d", i))
	}
	if got := NormalizeCVEs(in); len(got) != MaxPatchCVEs {
		t.Fatalf("len = %d, want %d", len(got), MaxPatchCVEs)
	}
}
