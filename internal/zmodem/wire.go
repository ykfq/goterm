package zmodem

// The writer side: frames exactly as lrzsz expects them.

// escapes reports whether a data byte must be written as DLE <b^0x40>.
func escapes(b byte) bool {
	switch b {
	case ZDLE, 0x10, 0x11, 0x13, 0x0d, 0x8d, 0x90, 0x91, 0x93:
		return true
	}
	return false
}

// hexChars are the digits a hex header is built from.
const hexChars = "0123456789abcdef"

// hexHeader renders PAD PAD ZDLE B <type, args, CRC as hex> CR LF. The
// checksum covers the type and the arguments.
func hexHeader(typ byte, args []byte) []byte {
	// A header carries exactly four argument bytes, zero when it has nothing to
	// say. Sending the bare type and a checksum — six digits — is a header a
	// real peer reads as type plus the start of its arguments, and the rest of
	// the session after it is noise.
	if len(args) > 4 {
		args = args[:4]
	}
	body := make([]byte, 0, 5)
	body = append(body, typ)
	body = append(body, args...)
	for len(body) < 5 {
		body = append(body, 0)
	}
	crc := CRC16(body)
	digits := make([]byte, 0, 2*len(body)+4)
	for _, b := range body {
		digits = append(digits, hexChars[b>>4], hexChars[b&0x0f])
	}
	digits = append(digits,
		hexChars[byte(crc>>12)],
		hexChars[byte(crc>>8)&0x0f],
		hexChars[byte(crc>>4)&0x0f],
		hexChars[byte(crc)&0x0f],
	)
	out := make([]byte, 0, 4+len(digits)+2)
	out = append(out, ZPAD, ZPAD, ZDLE, ZHEX)
	out = append(out, digits...)
	out = append(out, '\r', '\n')
	return out
}

// offsetBytes is a header word as lrzsz writes it: four bytes, little endian.
func offsetBytes(off uint32) []byte {
	return []byte{byte(off), byte(off >> 8), byte(off >> 16), byte(off >> 24)}
}

// readOffset is the same word coming the other way.
func readOffset(b []byte) uint32 {
	if len(b) < 4 {
		return 0
	}
	// lrzsz's header word is little endian: the ZEOF that says "8 bytes" came
	// through as 08 00 00 00, and read big endian it is 134217728.
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

// dataFrame renders one binary data frame in the form lrzsz writes:
//
//	PAD ZDLE A <type> <offset:4> <hdr crc:2>
//	<escaped payload> DLE <kind> <crc:2>
//	CR LF
//
// Two things here matter to anything but our own code. The four offset bytes
// are part of every binary frame — in a ZDATA frame they say where in the file
// the payload belongs — so a frame written without them reads to a peer as a
// file whose data begins four bytes early. And the header carries its own
// checksum before the payload starts, so a peer that does not find one there
// takes the first two payload bytes for it and calls the frame damaged.
//
// Both checksums cover the bytes themselves, not the escaped form: lrzsz
// updates its checksum with each byte as it picks it up, and only then decides
// whether the character has to be doubled with a ZDLE. A sender that signs the
// escaped stream disagrees with every lrzsz build it meets.
func dataFrame(typ byte, offset uint32, data []byte, kind byte) []byte {
	return chunkedFrame(typ, offset, data, kind, lrzszWindow)
}

// binaryHeader is a header with a position and no payload behind it, which is
// how lrzsz's sz says ZEOF: PAD ZDLE ZBIN type <word> CRC.
func binaryHeader(typ byte, word uint32) []byte {
	headCRC := CRC16(append([]byte{typ}, offsetBytes(word)...))
	out := make([]byte, 0, 13)
	out = append(out, ZPAD, ZDLE, ZBIN)
	out = append(out, escapeForCRC([]byte{typ})...)
	out = append(out, escapeForCRC(offsetBytes(word))...)
	return append(out, escapeForCRC([]byte{byte(headCRC >> 8), byte(headCRC)})...)
}

// trailer is what follows a subpacket's checksum. zm.c sends an XON after a
// ZCRCW — the receiver is about to answer — and nothing at all after ZCRCE, so a
// frame on the wire ends where the file does rather than with a stray CR LF.
func trailer(kind byte) []byte {
	if kind == ZCRCW || kind == ZCRCQ {
		return []byte{XON}
	}
	return nil
}

// chunkedFrame writes one frame whose payload is a run of subpackets of at most
// maxSub bytes each: ZCRCG says "the frame goes on", and kind ends it.
//
// lrzsz's sz sends a buffer as one frame of 1024-byte subpackets, and its rz
// reads no other shape: a frame per subpacket, each waiting for its own ack,
// was answered with "ZRPOS: start again" until the sender gave up.
func chunkedFrame(typ byte, offset uint32, data []byte, kind byte, maxSub int) []byte {
	out := make([]byte, 0, len(data)+32)
	out = append(out, dataHeader(typ, offset)...)
	if maxSub <= 0 || len(data) <= maxSub {
		out = append(out, subpacket(data, kind)...)
		return append(out, trailer(kind)...)
	}
	for at := 0; at < len(data); at += maxSub {
		end := at + maxSub
		if end > len(data) {
			end = len(data)
		}
		k := byte(ZCRCG)
		if end == len(data) {
			k = kind
		}
		out = append(out, subpacket(data[at:end], k)...)
	}
	return append(out, trailer(kind)...)
}

// dataHeader opens a ZBIN data frame: the offset the bytes start at, signed
// together with the frame type.
func dataHeader(typ byte, offset uint32) []byte {
	headCRC := CRC16(append([]byte{typ}, offsetBytes(offset)...))
	out := make([]byte, 0, 13)
	out = append(out, ZPAD, ZDLE, ZBIN)
	// lrzsz sends the type and the checksum through zsendline as well: a type of
	// 0x0d (ZCRC) or a checksum byte among the escaped values would otherwise
	// break the header exactly as it broke the subpacket trailer.
	out = append(out, escapeForCRC([]byte{typ})...)
	out = append(out, escapeForCRC(offsetBytes(offset))...)
	return append(out, escapeForCRC([]byte{byte(headCRC >> 8), byte(headCRC)})...)
}

// subpacket is one run of data inside a frame: escaped bytes, then the kind
// that says whether the frame goes on, and a checksum over both — the checksum
// lrzsz signs the kind byte with, not the bytes alone.
func subpacket(data []byte, kind byte) []byte {
	crc := CRC16(append(append([]byte{}, data...), kind))
	out := make([]byte, 0, len(data)+6)
	out = append(out, escapeForCRC(data)...)
	out = append(out, ZDLE, kind)
	// The checksum bytes are escaped like the data they sign: lrzsz writes them
	// with zsendline, and a CRC byte of 0x18 arrives as an escape prefix that
	// eats the byte after it — the frame is then damaged and the whole file is
	// asked for again. Only some files have a checksum like that, which is why
	// it looked like "certain files arrive garbled".
	return append(out, escapeForCRC([]byte{byte(crc >> 8), byte(crc)})...)
}

// escapeForCRC is the transmitted form of a run of bytes: the DLEs a peer has
// to read, whether or not they take part in a checksum.
func escapeForCRC(body []byte) []byte {
	out := make([]byte, 0, len(body))
	for _, b := range body {
		if escapes(b) {
			out = append(out, ZDLE, b^0x40)
			continue
		}
		out = append(out, b)
	}
	return out
}
