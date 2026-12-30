package main

import (
	"encoding/binary"
	"fmt"
)

// Exif/TIFF tag and type constants relevant to this tool.
const (
	tagExifIFDPointer = 0x8769
	tagFNumber        = 0x829D
	tagApertureValue  = 0x9202

	typeLong      = 4
	typeRational  = 5
	typeSRational = 10
)

var typeSize = map[uint16]int{
	1: 1, 2: 1, 3: 2, 4: 4, 5: 8,
	6: 1, 7: 1, 8: 2, 9: 4, 10: 8, 11: 4, 12: 8,
}

// ifdEntry describes one 12-byte IFD directory entry, located within data.
type ifdEntry struct {
	tag          uint16
	typ          uint16
	count        uint32
	valueFieldAt int // absolute offset in data of the 4-byte value/offset field
}

// tiffHeader holds the parsed byte order and first-IFD offset (relative to base).
type tiffHeader struct {
	base    int // absolute offset in data where the TIFF header starts
	bo      binary.ByteOrder
	ifd0Rel uint32
}

func parseTIFFHeader(data []byte, base int) (*tiffHeader, error) {
	if base < 0 || base+8 > len(data) {
		return nil, fmt.Errorf("truncated TIFF header")
	}
	var bo binary.ByteOrder
	switch {
	case data[base] == 'I' && data[base+1] == 'I':
		bo = binary.LittleEndian
	case data[base] == 'M' && data[base+1] == 'M':
		bo = binary.BigEndian
	default:
		return nil, fmt.Errorf("not a TIFF byte-order marker at offset %d", base)
	}
	magic := bo.Uint16(data[base+2 : base+4])
	if magic != 42 {
		return nil, fmt.Errorf("bad TIFF magic number %d", magic)
	}
	ifd0Rel := bo.Uint32(data[base+4 : base+8])
	return &tiffHeader{base: base, bo: bo, ifd0Rel: ifd0Rel}, nil
}

// findTagInIFD scans one IFD (absolute offset ifdAbs) for tag wantTag.
// It returns the entry if found, and the absolute offset of the next IFD
// (0 if none).
func findTagInIFD(data []byte, bo binary.ByteOrder, ifdAbs int, wantTag uint16) (entry ifdEntry, found bool, nextIFDAbs int, err error) {
	if ifdAbs < 0 || ifdAbs+2 > len(data) {
		return ifdEntry{}, false, 0, fmt.Errorf("truncated IFD at offset %d", ifdAbs)
	}
	count := int(bo.Uint16(data[ifdAbs : ifdAbs+2]))
	entriesEnd := ifdAbs + 2 + count*12
	if entriesEnd+4 > len(data) {
		return ifdEntry{}, false, 0, fmt.Errorf("truncated IFD at offset %d (count=%d)", ifdAbs, count)
	}
	for i := range count {
		pos := ifdAbs + 2 + i*12
		tag := bo.Uint16(data[pos : pos+2])
		typ := bo.Uint16(data[pos+2 : pos+4])
		cnt := bo.Uint32(data[pos+4 : pos+8])
		if tag == wantTag {
			entry = ifdEntry{tag: tag, typ: typ, count: cnt, valueFieldAt: pos + 8}
			found = true
		}
	}
	next := bo.Uint32(data[entriesEnd : entriesEnd+4])
	if next != 0 {
		nextIFDAbs = int(next) // relative to the TIFF base; caller adds base
	}
	return entry, found, nextIFDAbs, nil
}

// rationalLocation resolves where an entry's 8-byte RATIONAL/SRATIONAL value
// actually lives. For count==1 the value is always out-of-line (size 8 > 4),
// so the entry's value field holds an offset relative to the TIFF base.
func rationalLocation(data []byte, bo binary.ByteOrder, base int, e ifdEntry) (absPos int, signed bool, err error) {
	if e.typ != typeRational && e.typ != typeSRational {
		return 0, false, fmt.Errorf("tag 0x%04X has type %d, expected RATIONAL or SRATIONAL", e.tag, e.typ)
	}
	if e.count != 1 {
		return 0, false, fmt.Errorf("tag 0x%04X has count %d, expected 1", e.tag, e.count)
	}
	rel := bo.Uint32(data[e.valueFieldAt : e.valueFieldAt+4])
	abs := base + int(rel)
	if abs < 0 || abs+8 > len(data) {
		return 0, false, fmt.Errorf("tag 0x%04X value offset %d out of range", e.tag, abs)
	}
	return abs, e.typ == typeSRational, nil
}

func readRational(data []byte, bo binary.ByteOrder, absPos int, signed bool) (num, den uint32) {
	if signed {
		return uint32(int32(bo.Uint32(data[absPos : absPos+4]))), uint32(int32(bo.Uint32(data[absPos+4 : absPos+8])))
	}
	return bo.Uint32(data[absPos : absPos+4]), bo.Uint32(data[absPos+4 : absPos+8])
}

func writeRational(data []byte, bo binary.ByteOrder, absPos int, signed bool, num, den uint32) error {
	if signed {
		const maxSigned = 1<<31 - 1
		if num > maxSigned || den > maxSigned {
			return fmt.Errorf("value %d/%d does not fit in SRATIONAL", num, den)
		}
	}
	bo.PutUint32(data[absPos:absPos+4], num)
	bo.PutUint32(data[absPos+4:absPos+8], den)
	return nil
}

// locateExifIFD finds the Exif IFD via IFD0's ExifIFDPointer (tag 0x8769).
func locateExifIFD(data []byte, h *tiffHeader) (exifIFDAbs int, err error) {
	ifd0Abs := h.base + int(h.ifd0Rel)
	entry, found, _, err := findTagInIFD(data, h.bo, ifd0Abs, tagExifIFDPointer)
	if err != nil {
		return 0, fmt.Errorf("reading IFD0: %w", err)
	}
	if !found {
		return 0, fmt.Errorf("no ExifIFD pointer (tag 0x8769) found in IFD0")
	}
	if entry.typ != typeLong {
		return 0, fmt.Errorf("ExifIFD pointer has unexpected type %d", entry.typ)
	}
	rel := h.bo.Uint32(data[entry.valueFieldAt : entry.valueFieldAt+4])
	abs := h.base + int(rel)
	if abs < 0 || abs >= len(data) {
		return 0, fmt.Errorf("ExifIFD pointer out of range: %d", abs)
	}
	return abs, nil
}

// tagPatch describes the result of locating (and optionally patching) a
// rational tag in the Exif IFD.
type tagPatch struct {
	tag     uint16
	present bool
	absPos  int
	signed  bool
	oldNum  uint32
	oldDen  uint32
}

// locateExifRationalTag finds a RATIONAL/SRATIONAL tag within the Exif IFD.
func locateExifRationalTag(data []byte, h *tiffHeader, exifIFDAbs int, tag uint16) (tagPatch, error) {
	entry, found, _, err := findTagInIFD(data, h.bo, exifIFDAbs, tag)
	if err != nil {
		return tagPatch{}, fmt.Errorf("reading Exif IFD: %w", err)
	}
	if !found {
		return tagPatch{tag: tag, present: false}, nil
	}
	absPos, signed, err := rationalLocation(data, h.bo, h.base, entry)
	if err != nil {
		return tagPatch{}, fmt.Errorf("tag 0x%04X: %w", tag, err)
	}
	oldNum, oldDen := readRational(data, h.bo, absPos, signed)
	return tagPatch{tag: tag, present: true, absPos: absPos, signed: signed, oldNum: oldNum, oldDen: oldDen}, nil
}
