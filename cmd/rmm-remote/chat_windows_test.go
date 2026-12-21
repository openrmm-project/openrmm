//go:build windows

package main

import (
	"github.com/gorilla/websocket"
	"testing"
	"time"
	"unsafe"
)

// The RichEdit and owner-draw structures must match their Win32 layouts.
func TestChatWin32StructSizes(t *testing.T) {
	if got := unsafe.Sizeof(chatParaFormat{}); got != 188 {
		t.Errorf("PARAFORMAT2 size = %d, want 188", got)
	}
	if got := unsafe.Sizeof(chatCharFormat{}); got != 92 {
		t.Errorf("CHARFORMATW size = %d, want 92", got)
	}
	if got := unsafe.Sizeof(drawItemStruct{}); got != 64 {
		t.Errorf("DRAWITEMSTRUCT size = %d, want 64", got)
	}
}

// The layout keeps every part inside the window and in order, at the usual
// scales.
func TestChatLayoutFits(t *testing.T) {
	for _, dpi := range []int{96, 120, 144, 192} {
		l := newChatLayout(dpi)
		if !(l.headerH < int(l.msgs.Top) && l.msgs.Bottom < int32(l.composerTop) && int32(l.composerTop) < l.inputBox.Top) {
			t.Errorf("dpi %d: header, messages and composer overlap: %+v", dpi, l)
		}
		if l.inputBox.Right >= l.send.Left || l.send.Right > int32(l.w) || l.inputBox.Bottom > int32(l.h) {
			t.Errorf("dpi %d: input and Send do not fit: %+v", dpi, l)
		}
		if l.inputEdit.Top < l.inputBox.Top || l.inputEdit.Bottom > l.inputBox.Bottom {
			t.Errorf("dpi %d: the edit control leaves its box: %+v", dpi, l)
		}
	}
}

func TestChatUnicodeReply(t *testing.T) {
	replies := make(chan string, 2)
	cw := newChatWindow("OpenRMM chat regression test", func(text string) { replies <- text })
	defer cw.close()
	if cw.hwnd == 0 || cw.input == 0 || cw.history == 0 {
		t.Fatal("native chat controls failed to initialize")
	}
	for _, want := range []string{"Olá, técnico! Ação e resolução — 日本語", "Segunda resposta"} {
		procSendMessage.Call(cw.input, 0x000C, 0, uintptr(unsafe.Pointer(u16(want))))
		procSendMessage.Call(cw.input, wmKeyDown, vkReturn, 0)
		select {
		case got := <-replies:
			if got != want {
				t.Fatalf("reply = %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("native chat reply timed out")
		}
	}
}

func TestFilesOnlyRejectsDesktopControls(t *testing.T) {
	s := &session{out: make(chan wsMsg, 8), done: make(chan struct{})}
	for _, command := range []string{"cad", "uac", "lockinput", "chat", "mon"} {
		s.onMessage(websocket.TextMessage, []byte(`{"t":"`+command+`","enable":true,"text":"test"}`))
	}
	if len(s.out) != 0 {
		t.Fatal("files-only session processed a desktop command")
	}
}
