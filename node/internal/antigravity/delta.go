//go:build !android

package antigravity

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/bits"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	deltaMagic          = "MIRAAGYD1"
	deltaAnchor         = 64
	deltaStep           = 64
	deltaUnmatchedSkip  = 16
	maxDeltaBaseBytes   = 256 * 1024 * 1024
	maxDeltaOutputBytes = 1024 * 1024 * 1024
)

var (
	zstdOnce sync.Once
	zstdEnc  *zstd.Encoder
	zstdDec  *zstd.Decoder
	zstdErr  error
)

func initZstd() error {
	zstdOnce.Do(func() {
		zstdEnc, zstdErr = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
		if zstdErr != nil {
			return
		}
		zstdDec, zstdErr = zstd.NewReader(nil, zstd.WithDecoderMaxMemory(maxDeltaOutputBytes))
	})
	return zstdErr
}

func compressKeyframe(buf []byte) ([]byte, error) {
	if err := initZstd(); err != nil {
		return nil, err
	}
	return zstdEnc.EncodeAll(buf, make([]byte, 0, len(buf)/4+64)), nil
}

func decompressKeyframe(compressed []byte) ([]byte, error) {
	if err := initZstd(); err != nil {
		return nil, err
	}
	out, err := zstdDec.DecodeAll(compressed, nil)
	if err != nil {
		return nil, err
	}
	if len(out) > maxDeltaOutputBytes {
		return nil, errors.New("Antigravity checkpoint exceeds safety limit")
	}
	return out, nil
}

func hashWindow(buf []byte, off int) uint32 {
	h := uint32(2166136261)
	for i := 0; i < deltaAnchor; i += 4 {
		h ^= binary.LittleEndian.Uint32(buf[off+i:])
		h *= 16777619
	}
	return h
}

func appendDeltaVarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v&0x7f)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

func readDeltaVarint(buf []byte, at *int) (int, error) {
	var v uint64
	var shift uint
	for i := 0; i < 8; i++ {
		if *at >= len(buf) {
			return 0, errors.New("Truncated Antigravity delta")
		}
		b := buf[*at]
		*at++
		v |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			if v > maxDeltaOutputBytes {
				return 0, errors.New("Overflow in Antigravity delta")
			}
			return int(v), nil
		}
		shift += 7
	}
	return 0, errors.New("Malformed varint in Antigravity delta")
}

// Pure-Go byte-level copy/literal delta compressed with zstd. Wire-compatible
// with delta-v2 checkpoints across turns and platforms.
func encodeDelta(base, target []byte) ([]byte, error) {
	if len(base) > maxDeltaBaseBytes || len(target) > maxDeltaBaseBytes {
		return nil, errors.New("Delta input exceeds maximum supported size")
	}
	if err := initZstd(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString(deltaMagic)
	var hdr [24]byte
	h := appendDeltaVarint(hdr[:0], uint64(len(base)))
	h = appendDeltaVarint(h, uint64(len(target)))
	out.Write(h)

	if len(base) < deltaAnchor || len(target) < deltaAnchor {
		if len(target) > 0 {
			lh := appendDeltaVarint([]byte{0}, uint64(len(target)))
			out.Write(lh)
			out.Write(target)
		}
		return zstdEnc.EncodeAll(out.Bytes(), nil), nil
	}

	est := len(base) / deltaStep
	if est < 1 {
		est = 1
	}
	exp := bits.Len(uint(est * 2))
	if exp < 12 {
		exp = 12
	}
	if exp > 21 {
		exp = 21
	}
	slots := 1 << exp
	mask := uint32(slots - 1)
	keys := make([]uint32, slots)
	vals := make([]int32, slots)
	for i := range vals {
		vals[i] = -1
	}
	for off := 0; off+deltaAnchor <= len(base); off += deltaStep {
		hk := hashWindow(base, off)
		idx := hk & mask
		for p := 0; p < 4; p++ {
			if vals[idx] == -1 {
				break
			}
			idx = (idx + 1) & mask
		}
		keys[idx] = hk
		vals[idx] = int32(off)
	}

	litStart := 0
	pos := 0
	var opBuf [32]byte
	flushLiteral := func(end int) {
		if end <= litStart {
			return
		}
		b := append(opBuf[:0], 0)
		b = appendDeltaVarint(b, uint64(end-litStart))
		out.Write(b)
		out.Write(target[litStart:end])
		litStart = end
	}

	for pos+deltaAnchor <= len(target) {
		hk := hashWindow(target, pos)
		idx := hk & mask
		bestBase := -1
		bestLen := 0
		for p := 0; p < 4; p++ {
			bOff := int(vals[idx])
			if bOff == -1 {
				break
			}
			if keys[idx] == hk && bytes.Equal(base[bOff:bOff+deltaAnchor], target[pos:pos+deltaAnchor]) {
				n := deltaAnchor
				maxLen := len(base) - bOff
				if rem := len(target) - pos; rem < maxLen {
					maxLen = rem
				}
				for n+8 <= maxLen && binary.LittleEndian.Uint64(base[bOff+n:]) == binary.LittleEndian.Uint64(target[pos+n:]) {
					n += 8
				}
				for n < maxLen && base[bOff+n] == target[pos+n] {
					n++
				}
				if n > bestLen {
					bestLen = n
					bestBase = bOff
				}
			}
			idx = (idx + 1) & mask
		}
		if bestLen >= deltaAnchor {
			back := 0
			for pos-back > litStart && bestBase-back > 0 && target[pos-back-1] == base[bestBase-back-1] {
				back++
			}
			matchPos := pos - back
			matchBase := bestBase - back
			matchLen := bestLen + back
			flushLiteral(matchPos)
			b := append(opBuf[:0], 1)
			b = appendDeltaVarint(b, uint64(matchBase))
			b = appendDeltaVarint(b, uint64(matchLen))
			out.Write(b)
			pos = matchPos + matchLen
			litStart = pos
		} else {
			pos += deltaUnmatchedSkip
		}
	}
	flushLiteral(len(target))
	return zstdEnc.EncodeAll(out.Bytes(), nil), nil
}

func decodeDelta(base, compressed []byte) ([]byte, error) {
	if err := initZstd(); err != nil {
		return nil, err
	}
	raw, err := zstdDec.DecodeAll(compressed, nil)
	if err != nil {
		return nil, err
	}
	if len(raw) < len(deltaMagic) || string(raw[:len(deltaMagic)]) != deltaMagic {
		return nil, errors.New("Invalid Antigravity delta header")
	}
	at := len(deltaMagic)
	expectedBase, err := readDeltaVarint(raw, &at)
	if err != nil {
		return nil, err
	}
	expectedTarget, err := readDeltaVarint(raw, &at)
	if err != nil {
		return nil, err
	}
	if expectedBase != len(base) {
		return nil, errors.New("Antigravity delta base length mismatch")
	}
	if expectedTarget > maxDeltaOutputBytes {
		return nil, errors.New("Antigravity delta output exceeds safety limit")
	}
	dst := make([]byte, 0, expectedTarget)
	for at < len(raw) {
		tag := raw[at]
		at++
		switch tag {
		case 0:
			n, err := readDeltaVarint(raw, &at)
			if err != nil {
				return nil, err
			}
			if at+n > len(raw) || len(dst)+n > expectedTarget {
				return nil, errors.New("Invalid literal range in Antigravity delta")
			}
			dst = append(dst, raw[at:at+n]...)
			at += n
		case 1:
			off, err := readDeltaVarint(raw, &at)
			if err != nil {
				return nil, err
			}
			n, err := readDeltaVarint(raw, &at)
			if err != nil {
				return nil, err
			}
			if off+n > len(base) || len(dst)+n > expectedTarget {
				return nil, errors.New("Invalid copy range in Antigravity delta")
			}
			dst = append(dst, base[off:off+n]...)
		default:
			return nil, errors.New("Unknown opcode in Antigravity delta")
		}
	}
	if len(dst) != expectedTarget {
		return nil, errors.New("Antigravity delta output length mismatch")
	}
	return dst, nil
}
