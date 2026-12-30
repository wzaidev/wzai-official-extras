package state

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
)

// encodeWOFF converts a TrueType/OpenType (sfnt) font into WOFF 1.0.
//
// The status HTML must inline fonts as data URIs and the host envelope is
// capped at 8 MiB. The TTF fonts shipped with yenai (jnt.ttf, MapleMono) are
// barely compressible, while WOFF wraps each table in a zlib stream and cuts
// them by 35-55%, keeping the rendered document under the host limit.
func encodeWOFF(sfnt []byte) ([]byte, error) {
	if len(sfnt) < 12 {
		return nil, errors.New("woff: font too small")
	}
	flavor := binary.BigEndian.Uint32(sfnt[0:4])
	numTables := int(binary.BigEndian.Uint16(sfnt[4:6]))
	if numTables == 0 || 12+16*numTables > len(sfnt) {
		return nil, fmt.Errorf("woff: bad table directory (numTables=%d)", numTables)
	}

	type woffTable struct {
		tag      uint32
		checksum uint32
		orig     []byte
		comp     []byte
		offset   uint32
	}
	tables := make([]woffTable, 0, numTables)
	totalSfntSize := uint64(12 + 16*numTables)
	for i := 0; i < numTables; i++ {
		rec := sfnt[12+16*i : 12+16*(i+1)]
		tag := binary.BigEndian.Uint32(rec[0:4])
		checksum := binary.BigEndian.Uint32(rec[4:8])
		off := binary.BigEndian.Uint32(rec[8:12])
		length := binary.BigEndian.Uint32(rec[12:16])
		if uint64(off)+uint64(length) > uint64(len(sfnt)) {
			return nil, fmt.Errorf("woff: table %08x out of range", tag)
		}
		orig := sfnt[off : off+length]
		totalSfntSize += uint64((length + 3) &^ 3)

		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		_, werr := zw.Write(orig)
		cerr := zw.Close()
		if werr != nil || cerr != nil {
			return nil, fmt.Errorf("woff: compress table %08x: %v", tag, errors.Join(werr, cerr))
		}
		comp := zbuf.Bytes()
		if len(comp) >= len(orig) {
			comp = orig
		}
		tables = append(tables, woffTable{tag: tag, checksum: checksum, orig: orig, comp: comp})
	}

	// WOFF requires the table directory sorted by tag.
	sort.Slice(tables, func(i, j int) bool { return tables[i].tag < tables[j].tag })

	headerSize := 44
	dirSize := 20 * numTables
	dataStart := uint32(headerSize + dirSize)
	offset := dataStart
	for i := range tables {
		tables[i].offset = offset
		offset += uint32(len(tables[i].comp))
		pad := (4 - (offset % 4)) % 4
		offset += pad
	}
	totalLen := offset

	out := make([]byte, totalLen)
	// WOFF header (44 bytes).
	binary.BigEndian.PutUint32(out[0:4], 0x774F4646) // 'wOFF'
	binary.BigEndian.PutUint32(out[4:8], flavor)
	binary.BigEndian.PutUint32(out[8:12], totalLen)
	binary.BigEndian.PutUint16(out[12:14], uint16(numTables))
	binary.BigEndian.PutUint16(out[14:16], 0) // reserved
	binary.BigEndian.PutUint32(out[16:20], uint32(totalSfntSize))
	binary.BigEndian.PutUint16(out[20:22], 1) // majorVersion
	binary.BigEndian.PutUint16(out[22:24], 0) // minorVersion

	pos := headerSize
	for i, t := range tables {
		rec := out[pos : pos+20]
		binary.BigEndian.PutUint32(rec[0:4], t.tag)
		binary.BigEndian.PutUint32(rec[4:8], t.offset)
		binary.BigEndian.PutUint32(rec[8:12], uint32(len(t.comp)))
		binary.BigEndian.PutUint32(rec[12:16], uint32(len(t.orig)))
		binary.BigEndian.PutUint32(rec[16:20], t.checksum)
		copy(out[t.offset:], t.comp)
		// Padding bytes are already zero.
		pos += 20
		_ = i
	}
	return out, nil
}
