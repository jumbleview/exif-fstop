package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// --- synthetic TIFF builder -------------------------------------------------

type tiffBuilder struct {
	buf bytes.Buffer
	bo  binary.ByteOrder
}

func newTIFFBuilder() *tiffBuilder {
	b := &tiffBuilder{bo: binary.LittleEndian}
	b.buf.WriteString("II")
	b.u16(42)
	b.u32(8) // IFD0 starts right after the 8-byte header
	return b
}

func (b *tiffBuilder) u16(v uint16) {
	var tmp [2]byte
	b.bo.PutUint16(tmp[:], v)
	b.buf.Write(tmp[:])
}

func (b *tiffBuilder) u32(v uint32) {
	var tmp [4]byte
	b.bo.PutUint32(tmp[:], v)
	b.buf.Write(tmp[:])
}

// buildSyntheticTIFF builds a minimal but structurally real TIFF:
// IFD0 (just an ExifIFDPointer) -> Exif IFD (FNumber, optionally
// ApertureValue) -> out-of-line rational data.
func buildSyntheticTIFF(fNum, fDen uint32, includeApex bool, apexNum, apexDen uint32) []byte {
	b := newTIFFBuilder()

	// IFD0: 1 entry (ExifIFDPointer). We'll patch its value once we know
	// where the Exif IFD lands.
	ifd0EntryCount := 1
	exifIFDOffsetFieldPos := 8 + 2 + 8 // byte offset of the value field within the final buffer

	b.u16(uint16(ifd0EntryCount))
	b.u16(tagExifIFDPointer)
	b.u16(typeLong)
	b.u32(1)
	b.u32(0) // placeholder, patched below
	b.u32(0) // next IFD offset (none)

	exifIFDAbs := uint32(b.buf.Len())

	entryCount := 1
	if includeApex {
		entryCount = 2
	}
	b.u16(uint16(entryCount))

	// Reserve space for entries; we need to know where the out-of-line
	// rational data will go, which is right after the Exif IFD's "next
	// IFD offset" field.
	fNumEntryValuePos := b.buf.Len() + 8
	b.u16(tagFNumber)
	b.u16(typeRational)
	b.u32(1)
	b.u32(0) // placeholder

	var apexEntryValuePos int
	if includeApex {
		apexEntryValuePos = b.buf.Len() + 8
		b.u16(tagApertureValue)
		b.u16(typeRational)
		b.u32(1)
		b.u32(0) // placeholder
	}

	b.u32(0) // next IFD offset (none)

	fNumDataOffset := uint32(b.buf.Len())
	b.u32(fNum)
	b.u32(fDen)

	var apexDataOffset uint32
	if includeApex {
		apexDataOffset = uint32(b.buf.Len())
		b.u32(apexNum)
		b.u32(apexDen)
	}

	out := b.buf.Bytes()
	b.bo.PutUint32(out[exifIFDOffsetFieldPos:exifIFDOffsetFieldPos+4], exifIFDAbs)
	b.bo.PutUint32(out[fNumEntryValuePos:fNumEntryValuePos+4], fNumDataOffset)
	if includeApex {
		b.bo.PutUint32(out[apexEntryValuePos:apexEntryValuePos+4], apexDataOffset)
	}
	return out
}

func wrapInJPEG(tiff []byte) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0xFF, 0xD8}) // SOI
	payload := append([]byte(exifHeader), tiff...)
	segLen := len(payload) + 2
	buf.Write([]byte{0xFF, 0xE1})
	buf.Write([]byte{byte(segLen >> 8), byte(segLen)})
	buf.Write(payload)
	buf.Write([]byte{0xFF, 0xD9}) // EOI
	return buf.Bytes()
}

// --- rational.go -------------------------------------------------------------

func TestParseRational(t *testing.T) {
	cases := []struct {
		in       string
		num, den uint32
		wantErr  bool
	}{
		{"5.6", 28, 5, false},
		{"4", 4, 1, false},
		{"4.0", 4, 1, false},
		{"28/5", 28, 5, false},
		{"1.8", 9, 5, false},
		{"0", 0, 0, true},
		{"-1", 0, 0, true},
		{"abc", 0, 0, true},
		{"1/0", 0, 0, true},
		{"", 0, 0, true},
	}
	for _, c := range cases {
		num, den, err := parseRational(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseRational(%q): expected error, got %d/%d", c.in, num, den)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseRational(%q): unexpected error: %v", c.in, err)
			continue
		}
		if num != c.num || den != c.den {
			t.Errorf("parseRational(%q) = %d/%d, want %d/%d", c.in, num, den, c.num, c.den)
		}
	}
}

func TestApexFromFNumber(t *testing.T) {
	num, den, err := apexFromFNumber(28, 5) // f/5.6
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := float64(num) / float64(den)
	want := 2 * math.Log2(5.6)
	if math.Abs(got-want) > 1e-5 {
		t.Errorf("apex = %v, want %v", got, want)
	}
}

// --- tiff.go / jpeg.go --------------------------------------------------------

func TestTIFFRoundTrip(t *testing.T) {
	data := buildSyntheticTIFF(28, 10, true, 2970854, 1000000) // f/2.8

	header, err := parseTIFFHeader(data, 0)
	if err != nil {
		t.Fatalf("parseTIFFHeader: %v", err)
	}
	exifIFDAbs, err := locateExifIFD(data, header)
	if err != nil {
		t.Fatalf("locateExifIFD: %v", err)
	}

	fn, err := locateExifRationalTag(data, header, exifIFDAbs, tagFNumber)
	if err != nil {
		t.Fatalf("locateExifRationalTag(FNumber): %v", err)
	}
	if !fn.present || fn.oldNum != 28 || fn.oldDen != 10 {
		t.Fatalf("FNumber = present=%v %d/%d, want 28/10", fn.present, fn.oldNum, fn.oldDen)
	}

	if err := writeRational(data, header.bo, fn.absPos, fn.signed, 56, 10); err != nil {
		t.Fatalf("writeRational: %v", err)
	}

	fn2, err := locateExifRationalTag(data, header, exifIFDAbs, tagFNumber)
	if err != nil {
		t.Fatalf("locateExifRationalTag after write: %v", err)
	}
	if fn2.oldNum != 56 || fn2.oldDen != 10 {
		t.Fatalf("after patch, FNumber = %d/%d, want 56/10", fn2.oldNum, fn2.oldDen)
	}
}

func TestJPEGTIFFBase(t *testing.T) {
	tiff := buildSyntheticTIFF(28, 10, false, 0, 0)
	jpeg := wrapInJPEG(tiff)

	base, err := findJPEGTIFFBase(jpeg)
	if err != nil {
		t.Fatalf("findJPEGTIFFBase: %v", err)
	}
	if !bytes.Equal(jpeg[base:base+8], tiff[:8]) {
		t.Fatalf("TIFF base %d does not point at the embedded TIFF header", base)
	}
}

// --- end-to-end via processFile ----------------------------------------------

func TestProcessFileJPEGEndToEnd(t *testing.T) {
	tiff := buildSyntheticTIFF(28, 10, true, 2970854, 1000000) // f/2.8
	jpeg := wrapInJPEG(tiff)

	dir := t.TempDir()
	path := filepath.Join(dir, "sample.jpg")
	if err := os.WriteFile(path, jpeg, 0o644); err != nil {
		t.Fatal(err)
	}

	newNum, newDen, err := parseRational("5.6")
	if err != nil {
		t.Fatal(err)
	}
	apexNum, apexDen, err := apexFromFNumber(newNum, newDen)
	if err != nil {
		t.Fatal(err)
	}

	if err := processFile(path, newNum, newDen, true, apexNum, apexDen, false, true, false); err != nil {
		t.Fatalf("processFile: %v", err)
	}

	patched, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(patched) != len(jpeg) {
		t.Fatalf("file size changed: %d -> %d", len(jpeg), len(patched))
	}

	base, err := findJPEGTIFFBase(patched)
	if err != nil {
		t.Fatalf("findJPEGTIFFBase on patched file: %v", err)
	}
	header, err := parseTIFFHeader(patched, base)
	if err != nil {
		t.Fatal(err)
	}
	exifIFDAbs, err := locateExifIFD(patched, header)
	if err != nil {
		t.Fatal(err)
	}
	fn, err := locateExifRationalTag(patched, header, exifIFDAbs, tagFNumber)
	if err != nil {
		t.Fatal(err)
	}
	if fn.oldNum != newNum || fn.oldDen != newDen {
		t.Fatalf("patched FNumber = %d/%d, want %d/%d", fn.oldNum, fn.oldDen, newNum, newDen)
	}
	av, err := locateExifRationalTag(patched, header, exifIFDAbs, tagApertureValue)
	if err != nil {
		t.Fatal(err)
	}
	if av.oldNum != apexNum || av.oldDen != apexDen {
		t.Fatalf("patched ApertureValue = %d/%d, want %d/%d", av.oldNum, av.oldDen, apexNum, apexDen)
	}

	// Every byte outside the two 8-byte rational slots must be untouched.
	fnAbs := base // we know FNumber/ApertureValue positions only indirectly; re-derive via original
	_ = fnAbs
	origFNEntry, _ := locateExifRationalTag(jpeg, header, exifIFDAbs, tagFNumber)
	origAVEntry, _ := locateExifRationalTag(jpeg, header, exifIFDAbs, tagApertureValue)
	for i := range jpeg {
		inFN := i >= origFNEntry.absPos && i < origFNEntry.absPos+8
		inAV := i >= origAVEntry.absPos && i < origAVEntry.absPos+8
		if inFN || inAV {
			continue
		}
		if jpeg[i] != patched[i] {
			t.Fatalf("byte %d changed outside the patched rational fields: %02x -> %02x", i, jpeg[i], patched[i])
		}
	}

	backup, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatalf("reading backup: %v", err)
	}
	if !bytes.Equal(backup, jpeg) {
		t.Fatalf("backup does not match original file")
	}
}

func TestProcessFileDryRunDoesNotWrite(t *testing.T) {
	tiff := buildSyntheticTIFF(28, 10, false, 0, 0)
	jpeg := wrapInJPEG(tiff)

	dir := t.TempDir()
	path := filepath.Join(dir, "sample.jpg")
	if err := os.WriteFile(path, jpeg, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := processFile(path, 56, 10, false, 0, 0, true, false, false); err != nil {
		t.Fatalf("processFile (dry run): %v", err)
	}

	unchanged, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(unchanged, jpeg) {
		t.Fatalf("dry run modified the file on disk")
	}
}

func TestProcessFileMissingFNumber(t *testing.T) {
	// Build a TIFF whose Exif IFD has zero entries, so FNumber is absent.
	b := newTIFFBuilder()
	b.u16(1)
	b.u16(tagExifIFDPointer)
	b.u16(typeLong)
	b.u32(1)
	exifIFDOffsetFieldPos := b.buf.Len()
	b.u32(0)
	b.u32(0)
	exifIFDAbs := uint32(b.buf.Len())
	b.u16(0) // zero entries
	b.u32(0) // next IFD
	out := b.buf.Bytes()
	b.bo.PutUint32(out[exifIFDOffsetFieldPos:exifIFDOffsetFieldPos+4], exifIFDAbs)

	jpeg := wrapInJPEG(out)
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.jpg")
	if err := os.WriteFile(path, jpeg, 0o644); err != nil {
		t.Fatal(err)
	}

	err := processFile(path, 56, 10, false, 0, 0, true, false, false)
	if err == nil {
		t.Fatal("expected an error for a file with no FNumber tag")
	}
}
