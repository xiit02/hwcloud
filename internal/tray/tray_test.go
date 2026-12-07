package tray

import (
	"encoding/binary"
	"testing"
)

func TestBuildIconICOValidHeader(t *testing.T) {
	ico := BuildIconICO()
	if len(ico) != 6+16+40+32*32*4+32*4 {
		t.Fatalf("unexpected ico length: %d", len(ico))
	}
	if binary.LittleEndian.Uint16(ico[2:4]) != 1 || binary.LittleEndian.Uint16(ico[4:6]) != 1 {
		t.Fatalf("invalid ICONDIR header")
	}
	if ico[6] != 32 || ico[7] != 32 || binary.LittleEndian.Uint16(ico[12:14]) != 32 {
		t.Fatalf("unexpected ICONDIRENTRY dimensions")
	}
}
