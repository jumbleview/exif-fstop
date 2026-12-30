package main

import (
	"encoding/binary"
	"fmt"
)

// Tags whose value is itself an offset into the TIFF/Exif data, even when
// the tag's own storage is "inline" by ordinary TIFF type-size rules.
// ifdPointerTags additionally identify where the target is itself another
// IFD, worth recursing into; dataPointerTags (e.g. the JPEG thumbnail
// offset) point at opaque data and must be adjusted but never recursed
// into.
var ifdPointerTags = map[uint16]bool{
	0x8769: true, // ExifIFDPointer
	0x8825: true, // GPSInfoIFDPointer
	0xA005: true, // InteroperabilityIFDPointer
}

var dataPointerTags = map[uint16]bool{
	0x0201: true, // JPEGInterchangeFormat (thumbnail offset)
}

type newTagSpec struct {
	tag      uint16
	num, den uint32
}

// shiftFunc returns a function mapping an old absolute byte position to its
// new absolute position after splicing entryBytes in at insertPosAbs and
// valueBytes in at appendPosAbs (appendPosAbs >= insertPosAbs, both measured
// in the OLD, pre-insertion buffer).
func shiftFunc(insertPosAbs, appendPosAbs, entryBytes, valueBytes int) func(int) int {
	return func(p int) int {
		switch {
		case p < insertPosAbs:
			return p
		case p < appendPosAbs:
			return p + entryBytes
		default:
			return p + entryBytes + valueBytes
		}
	}
}

// insertMissingExifTags inserts new count-1 RATIONAL entries into the Exif
// IFD at exifIFDAbs (whose current entry table ends at insertPosAbs, i.e.
// exifIFDAbs+2+existingCount*12), and appends their 8-byte values at
// appendPosAbs - the end of the self-contained region this TIFF structure
// lives in (for a JPEG, the end of the APP1 payload; passing len(data) for
// a bare TIFF/DNG would also work, but that path isn't used - insertion is
// JPEG-only).
//
// Every offset recorded anywhere in the IFD chain reachable from IFD0 (the
// chain itself, the Exif IFD, GPS IFD, Interop IFD, and any thumbnail
// offset) is fixed up to account for the inserted bytes, so nothing already
// in the file is left pointing at the wrong place.
func insertMissingExifTags(data []byte, h *tiffHeader, exifIFDAbs, insertPosAbs, appendPosAbs int, tags []newTagSpec) ([]byte, error) {
	if len(tags) == 0 {
		return data, nil
	}
	if appendPosAbs < insertPosAbs {
		return nil, fmt.Errorf("internal error: append position precedes insert position")
	}
	bo := h.bo
	entryBytes := len(tags) * 12
	valueBytes := len(tags) * 8
	shift := shiftFunc(insertPosAbs, appendPosAbs, entryBytes, valueBytes)

	newEntries := make([]byte, entryBytes)
	newValues := make([]byte, valueBytes)
	for i, t := range tags {
		ePos := i * 12
		bo.PutUint16(newEntries[ePos:ePos+2], t.tag)
		bo.PutUint16(newEntries[ePos+2:ePos+4], typeRational)
		bo.PutUint32(newEntries[ePos+4:ePos+8], 1)
		valueAbs := appendPosAbs + entryBytes + i*8 // where this tag's value lands, in NEW coordinates
		bo.PutUint32(newEntries[ePos+8:ePos+12], uint32(valueAbs-h.base))

		vPos := i * 8
		bo.PutUint32(newValues[vPos:vPos+4], t.num)
		bo.PutUint32(newValues[vPos+4:vPos+8], t.den)
	}

	newData := make([]byte, 0, len(data)+entryBytes+valueBytes)
	newData = append(newData, data[:insertPosAbs]...)
	newData = append(newData, newEntries...)
	newData = append(newData, data[insertPosAbs:appendPosAbs]...)
	newData = append(newData, newValues...)
	newData = append(newData, data[appendPosAbs:]...)

	// Bump the Exif IFD's entry count. Its position is always before
	// insertPosAbs by construction (insertPosAbs is defined relative to
	// it), so it never shifts.
	oldCount := bo.Uint16(newData[exifIFDAbs : exifIFDAbs+2])
	bo.PutUint16(newData[exifIFDAbs:exifIFDAbs+2], oldCount+uint16(len(tags)))

	// Fix up every offset reachable from IFD0.
	ifd0AbsOld := h.base + int(h.ifd0Rel)
	if err := fixupIFDChain(data, newData, bo, h.base, ifd0AbsOld, shift, map[int]bool{}); err != nil {
		return nil, err
	}

	return newData, nil
}

// fixupIFDChain walks one IFD chain (following "next IFD" links) starting
// at ifdAbsOld, reading structure (tags/types/counts/old values) from the
// pre-insertion buffer orig, and writes adjusted offsets into newData. It
// recurses into any IFD reached through ifdPointerTags.
func fixupIFDChain(orig, newData []byte, bo binary.ByteOrder, base, ifdAbsOld int, shift func(int) int, visited map[int]bool) error {
	for ifdAbsOld != 0 {
		if visited[ifdAbsOld] {
			return fmt.Errorf("cyclic or overlapping IFD chain detected at offset %d", ifdAbsOld)
		}
		visited[ifdAbsOld] = true

		if ifdAbsOld < 0 || ifdAbsOld+2 > len(orig) {
			return fmt.Errorf("truncated IFD at offset %d", ifdAbsOld)
		}
		count := int(bo.Uint16(orig[ifdAbsOld : ifdAbsOld+2]))
		entriesEnd := ifdAbsOld + 2 + count*12
		if entriesEnd+4 > len(orig) {
			return fmt.Errorf("truncated IFD at offset %d (count=%d)", ifdAbsOld, count)
		}

		for i := range count {
			pos := ifdAbsOld + 2 + i*12
			tag := bo.Uint16(orig[pos : pos+2])
			typ := bo.Uint16(orig[pos+2 : pos+4])
			cnt := bo.Uint32(orig[pos+4 : pos+8])
			sz := typeSize[typ] * int(cnt)
			fieldOldPos := pos + 8

			if sz <= 4 && !ifdPointerTags[tag] && !dataPointerTags[tag] {
				continue // ordinary inline value, not an offset - leave untouched
			}
			oldRel := bo.Uint32(orig[fieldOldPos : fieldOldPos+4])
			oldAbs := base + int(oldRel)
			newFieldPos := shift(fieldOldPos)
			newAbs := shift(oldAbs)
			bo.PutUint32(newData[newFieldPos:newFieldPos+4], uint32(newAbs-base))

			if ifdPointerTags[tag] {
				if err := fixupIFDChain(orig, newData, bo, base, oldAbs, shift, visited); err != nil {
					return err
				}
			}
		}

		nextOld := bo.Uint32(orig[entriesEnd : entriesEnd+4])
		if nextOld == 0 {
			return nil
		}
		nextOldAbs := base + int(nextOld)
		newNextFieldPos := shift(entriesEnd)
		newNextAbs := shift(nextOldAbs)
		bo.PutUint32(newData[newNextFieldPos:newNextFieldPos+4], uint32(newNextAbs-base))
		ifdAbsOld = nextOldAbs
	}
	return nil
}
