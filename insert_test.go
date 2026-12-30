package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// buildTIFFWithThumbnail builds a TIFF shaped like a real camera JPEG's
// embedded Exif: IFD0 -> ExifIFD (missing FNumber/ApertureValue, but
// carrying one pre-existing out-of-line RATIONAL tag and one inline tag)
// -> IFD1 (thumbnail, with a JPEGInterchangeFormat offset/length pair) ->
// thumbnail bytes. This exercises every kind of offset the insertion code
// has to fix up.
func buildTIFFWithThumbnail(exposureNum, exposureDen uint32, thumbnail []byte) []byte {
	b := newTIFFBuilder()

	// --- IFD0: just the ExifIFDPointer, chained to IFD1 ---
	exifIFDOffsetFieldPos := 8 + 2 + 8
	b.u16(1)
	b.u16(tagExifIFDPointer)
	b.u16(typeLong)
	b.u32(1)
	b.u32(0) // placeholder
	ifd0NextFieldPos := b.buf.Len()
	b.u32(0) // placeholder: IFD1 offset

	exifIFDAbs := uint32(b.buf.Len())

	// --- Exif IFD: ExposureTime (out-of-line RATIONAL) + ExifVersion (inline) ---
	b.u16(2)
	expEntryValuePos := b.buf.Len() + 8
	b.u16(0x829A) // ExposureTime
	b.u16(typeRational)
	b.u32(1)
	b.u32(0) // placeholder

	b.u16(0x9000) // ExifVersion, UNDEFINED count 4, fits inline
	b.u16(7)
	b.u32(4)
	b.buf.WriteString("0231")

	b.u32(0) // Exif IFD next (none)

	expDataOffset := uint32(b.buf.Len())
	b.u32(exposureNum)
	b.u32(exposureDen)

	// --- IFD1: thumbnail ---
	ifd1Abs := uint32(b.buf.Len())
	b.u16(2)
	b.u16(0x0201) // JPEGInterchangeFormat (thumbnail offset) - a data pointer, inline-sized but still an offset
	b.u16(typeLong)
	b.u32(1)
	thumbOffsetFieldPos := b.buf.Len()
	b.u32(0) // placeholder

	b.u16(0x0202) // JPEGInterchangeFormatLength - NOT a pointer, must stay untouched
	b.u16(typeLong)
	b.u32(1)
	b.u32(uint32(len(thumbnail)))

	b.u32(0) // IFD1 next (none)

	thumbDataOffset := uint32(b.buf.Len())
	b.buf.Write(thumbnail)

	out := b.buf.Bytes()
	b.bo.PutUint32(out[exifIFDOffsetFieldPos:exifIFDOffsetFieldPos+4], exifIFDAbs)
	b.bo.PutUint32(out[ifd0NextFieldPos:ifd0NextFieldPos+4], ifd1Abs)
	b.bo.PutUint32(out[expEntryValuePos:expEntryValuePos+4], expDataOffset)
	b.bo.PutUint32(out[thumbOffsetFieldPos:thumbOffsetFieldPos+4], thumbDataOffset)
	return out
}

func TestProcessFileInsertMissingJPEG(t *testing.T) {
	thumbnail := bytes.Repeat([]byte{0xAA, 0xBB, 0xCC, 0xDD}, 4) // 16 recognizable bytes
	tiff := buildTIFFWithThumbnail(10, 500, thumbnail)           // ExposureTime = 10/500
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

	if err := processFile(path, newNum, newDen, true, apexNum, apexDen, false, false, true); err != nil {
		t.Fatalf("processFile with insertMissing: %v", err)
	}

	patched, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	wantGrowth := 2 * (12 + 8) // 2 new tags, 12-byte entry + 8-byte value each
	if len(patched) != len(jpeg)+wantGrowth {
		t.Fatalf("file size = %d, want %d (orig %d + growth %d)", len(patched), len(jpeg)+wantGrowth, len(jpeg), wantGrowth)
	}

	base, err := findJPEGTIFFBase(patched)
	if err != nil {
		t.Fatalf("findJPEGTIFFBase: %v", err)
	}
	header, err := parseTIFFHeader(patched, base)
	if err != nil {
		t.Fatal(err)
	}
	exifIFDAbs, err := locateExifIFD(patched, header)
	if err != nil {
		t.Fatalf("locateExifIFD: %v", err)
	}

	fn, err := locateExifRationalTag(patched, header, exifIFDAbs, tagFNumber)
	if err != nil || !fn.present {
		t.Fatalf("FNumber not found after insert: present=%v err=%v", fn.present, err)
	}
	if fn.oldNum != newNum || fn.oldDen != newDen {
		t.Errorf("FNumber = %d/%d, want %d/%d", fn.oldNum, fn.oldDen, newNum, newDen)
	}

	av, err := locateExifRationalTag(patched, header, exifIFDAbs, tagApertureValue)
	if err != nil || !av.present {
		t.Fatalf("ApertureValue not found after insert: present=%v err=%v", av.present, err)
	}
	if av.oldNum != apexNum || av.oldDen != apexDen {
		t.Errorf("ApertureValue = %d/%d, want %d/%d", av.oldNum, av.oldDen, apexNum, apexDen)
	}

	// The pre-existing out-of-line ExposureTime tag must still resolve to
	// its original value, from its (now shifted) location.
	exp, err := locateExifRationalTag(patched, header, exifIFDAbs, 0x829A)
	if err != nil || !exp.present {
		t.Fatalf("ExposureTime lost after insert: present=%v err=%v", exp.present, err)
	}
	if exp.oldNum != 10 || exp.oldDen != 500 {
		t.Errorf("ExposureTime = %d/%d, want 10/500 (corrupted by insert)", exp.oldNum, exp.oldDen)
	}

	// Walk IFD0 -> IFD1 by hand and confirm the thumbnail pointer/length
	// and thumbnail bytes survived the shift intact.
	bo := header.bo
	ifd0Abs := header.base + int(header.ifd0Rel)
	ifd0Count := int(bo.Uint16(patched[ifd0Abs : ifd0Abs+2]))
	ifd1Rel := bo.Uint32(patched[ifd0Abs+2+ifd0Count*12 : ifd0Abs+2+ifd0Count*12+4])
	ifd1Abs := header.base + int(ifd1Rel)

	var thumbOffsetRel, thumbLen uint32
	ifd1Count := int(bo.Uint16(patched[ifd1Abs : ifd1Abs+2]))
	for i := range ifd1Count {
		pos := ifd1Abs + 2 + i*12
		tag := bo.Uint16(patched[pos : pos+2])
		val := bo.Uint32(patched[pos+8 : pos+12])
		switch tag {
		case 0x0201:
			thumbOffsetRel = val
		case 0x0202:
			thumbLen = val
		}
	}
	if int(thumbLen) != len(thumbnail) {
		t.Fatalf("thumbnail length tag = %d, want %d (should never shift)", thumbLen, len(thumbnail))
	}
	thumbAbs := header.base + int(thumbOffsetRel)
	got := patched[thumbAbs : thumbAbs+len(thumbnail)]
	if !bytes.Equal(got, thumbnail) {
		t.Fatalf("thumbnail bytes at shifted offset = % x, want % x", got, thumbnail)
	}

	// ExifVersion (inline, non-pointer) must be untouched content.
	exifVersionFound := false
	exifCount := int(bo.Uint16(patched[exifIFDAbs : exifIFDAbs+2]))
	for i := range exifCount {
		pos := exifIFDAbs + 2 + i*12
		if bo.Uint16(patched[pos:pos+2]) == 0x9000 {
			exifVersionFound = true
			if string(patched[pos+8:pos+12]) != "0231" {
				t.Errorf("ExifVersion inline value corrupted: %q", patched[pos+8:pos+12])
			}
		}
	}
	if !exifVersionFound {
		t.Fatal("ExifVersion tag lost after insert")
	}

	// The APP1 segment's declared length must match its actual grown size.
	seg, err := findJPEGExifSegment(patched)
	if err != nil {
		t.Fatalf("findJPEGExifSegment on patched file: %v", err)
	}
	declaredLen := int(binary.BigEndian.Uint16(patched[seg.lengthFieldAt : seg.lengthFieldAt+2]))
	actualLen := seg.payloadEnd - (seg.lengthFieldAt + 2)
	if declaredLen != actualLen+2 {
		t.Errorf("APP1 declared length %d does not match actual payload span (%d, +2 for the length field itself)", declaredLen, actualLen+2)
	}
}

func TestProcessFileInsertMissingRefusedWithoutFlag(t *testing.T) {
	tiff := buildTIFFWithThumbnail(10, 500, []byte{1, 2, 3, 4})
	jpeg := wrapInJPEG(tiff)
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.jpg")
	if err := os.WriteFile(path, jpeg, 0o644); err != nil {
		t.Fatal(err)
	}

	err := processFile(path, 56, 10, false, 0, 0, true, false, false) // insertMissing=false
	if err == nil {
		t.Fatal("expected an error when FNumber is missing and -insert-missing is not set")
	}

	unchanged, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(unchanged, jpeg) {
		t.Fatal("file was modified despite the missing-tag error")
	}
}

func TestProcessFileInsertMissingRefusedForDNG(t *testing.T) {
	tiff := buildTIFFWithThumbnail(10, 500, []byte{1, 2, 3, 4})
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.dng")
	if err := os.WriteFile(path, tiff, 0o644); err != nil {
		t.Fatal(err)
	}

	err := processFile(path, 56, 10, false, 0, 0, true, false, true) // insertMissing=true, but DNG
	if err == nil {
		t.Fatal("expected insertion into a DNG/TIFF to be refused even with -insert-missing")
	}
}
