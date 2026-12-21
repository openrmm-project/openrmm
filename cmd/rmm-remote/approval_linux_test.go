//go:build linux

package main

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/image/math/fixed"
)

func TestApprovalLinuxIdentity(t *testing.T) {
	for _, depth := range []byte{16, 24, 32} {
		fonts := newWindowFonts(depth)
		for _, name := range []string{"", "José Sá", strings.Repeat("W", 60)} {
			msg := approvalMessage(name)
			f, lines := fonts.approvalText(msg)
			got := strings.ReplaceAll(strings.Join(lines, ""), " ", "")
			if f.face != fonts.bold.face || got != strings.ReplaceAll(msg, " ", "") {
				t.Fatalf("depth %d: lost name in %q", depth, lines)
			}
		}
		for _, name := range []string{"João \U0010ffff", strings.Repeat("\U0010ffff", 60)} {
			f, lines := fonts.approvalText(approvalMessage(name))
			text := strings.Join(lines, " ")
			if !strings.Contains(text, "Name unavailable") || !strings.Contains(text, "Verify the technician's identity") || strings.ContainsAny(text, "?\U0010ffff") {
				t.Fatalf("depth %d: incomplete warning %q", depth, text)
			}
			bottom := chatHeaderH + 16 + f.ascent + len(lines)*(f.ascent+f.descent+3) + 4 + fonts.body.descent
			if bottom > linuxApprovalH-linuxApprovalFooterH {
				t.Fatalf("depth %d: warning overlaps countdown: %q", depth, lines)
			}
		}
	}
}

func TestApprovalLinuxSystemFont(t *testing.T) {
	fonts := newWindowFonts(24)
	message := approvalMessage("田中 太郎")
	if fonts.approvalLines(fonts.bold, message) != nil {
		t.Fatal("test requires a name outside the embedded font")
	}
	f, lines := fonts.approvalText(message)
	if f.face == fonts.bold.face {
		if _, err := os.Stat("/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc"); os.IsNotExist(err) && strings.Contains(strings.Join(lines, " "), "Name unavailable") {
			return // minimal installations can only show the verification warning
		}
		t.Fatalf("expected CJK fallback font or a verification warning, got %q", lines)
	}
	if f.face == nil || strings.Join(lines, " ") != message {
		t.Fatalf("did not render the full name with the system font: %q", lines)
	}
	for _, r := range "田中太郎" {
		if _, _, _, _, ok := f.face.Glyph(fixed.P(0, f.ascent), r); !ok {
			t.Errorf("missing glyph %q", r)
		}
	}
}
