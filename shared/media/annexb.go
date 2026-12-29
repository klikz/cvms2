// Package media contains helpers for H.264/H.265 Annex-B elementary streams.
package media

import (
	"bytes"
	"fmt"
	"io"
)

var startCode = []byte{0, 0, 1}

// AU is one access unit: a list of NAL units without start codes.
type AU [][]byte

// SplitNALUs splits an Annex-B buffer into NAL units (start codes removed).
func SplitNALUs(b []byte) [][]byte {
	var out [][]byte
	i := bytes.Index(b, startCode)
	if i < 0 {
		if len(b) > 0 {
			return [][]byte{b}
		}
		return nil
	}
	b = b[i+3:]
	for {
		j := bytes.Index(b, startCode)
		if j < 0 {
			if n := trimTrailingZeros(b); len(n) > 0 {
				out = append(out, n)
			}
			return out
		}
		if n := trimTrailingZeros(b[:j]); len(n) > 0 {
			out = append(out, n)
		}
		b = b[j+3:]
	}
}

// JoinAnnexB serializes NAL units with 4-byte start codes.
func JoinAnnexB(au AU) []byte {
	n := 0
	for _, nal := range au {
		n += 4 + len(nal)
	}
	return AppendAnnexB(make([]byte, 0, n), au)
}

// AppendAnnexB appends au to dst with 4-byte start codes and returns the
// extended slice. Callers that build a larger buffer (for example a protocol
// frame) use it to avoid the intermediate allocation JoinAnnexB needs.
func AppendAnnexB(dst []byte, au AU) []byte {
	for _, nal := range au {
		dst = append(dst, 0, 0, 0, 1)
		dst = append(dst, nal...)
	}
	return dst
}

func trimTrailingZeros(b []byte) []byte {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

// NALType returns the NAL unit type for the codec.
func NALType(codec string, nal []byte) int {
	if len(nal) == 0 {
		return -1
	}
	if codec == "h265" {
		return int(nal[0]>>1) & 0x3f
	}
	return int(nal[0] & 0x1f)
}

func isVCL(codec string, nal []byte) bool {
	t := NALType(codec, nal)
	if codec == "h265" {
		return t >= 0 && t <= 31
	}
	return t >= 1 && t <= 5
}

// startsNewAU reports whether nal begins a new access unit, given that the
// current AU already contains a VCL NAL.
func startsNewAU(codec string, nal []byte) bool {
	t := NALType(codec, nal)
	if codec == "h265" {
		switch {
		case t >= 0 && t <= 31:
			// first_slice_segment_in_pic_flag
			return len(nal) > 2 && nal[2]&0x80 != 0
		case t == 32, t == 33, t == 34, t == 35, t == 39, (t >= 41 && t <= 44), (t >= 48 && t <= 55):
			return true
		}
		return false
	}
	switch {
	case t == 1 || t == 2 || t == 5:
		// first_mb_in_slice == 0 -> ue(v) starts with bit 1
		return len(nal) > 1 && nal[1]&0x80 != 0
	case t == 6, t == 7, t == 8, t == 9, (t >= 14 && t <= 18):
		return true
	}
	return false
}

// IsKeyframe reports whether the AU is a random access point.
func IsKeyframe(codec string, au AU) bool {
	for _, nal := range au {
		t := NALType(codec, nal)
		if codec == "h265" {
			if t >= 16 && t <= 21 {
				return true
			}
		} else if t == 5 {
			return true
		}
	}
	return false
}

const (
	defaultMaxNALBytes = 16 << 20
	defaultMaxAUBytes  = 64 << 20
)

// AUReader reads an Annex-B stream and yields complete access units.
type AUReader struct {
	r        io.Reader
	codec    string
	buf      []byte
	scan     int
	synced   bool
	cur      AU
	curVCL   bool
	curBytes int
	tmp      []byte

	// terminalErr is set when the underlying reader can produce no more data.
	// nextErr delays that error until the current complete AU has been returned.
	terminalErr error
	nextErr     error
	maxNALBytes int
	maxAUBytes  int
}

// NewAUReader creates a reader for codec "h264" or "h265".
func NewAUReader(r io.Reader, codec string) *AUReader {
	return &AUReader{
		r: r, codec: codec, tmp: make([]byte, 64*1024),
		maxNALBytes: defaultMaxNALBytes, maxAUBytes: defaultMaxAUBytes,
	}
}

func (a *AUReader) nalLimit() int {
	if a.maxNALBytes > 0 {
		return a.maxNALBytes
	}
	return defaultMaxNALBytes
}

func (a *AUReader) auLimit() int {
	if a.maxAUBytes > 0 {
		return a.maxAUBytes
	}
	return defaultMaxAUBytes
}

func (a *AUReader) resetAU() {
	a.cur = nil
	a.curVCL = false
	a.curBytes = 0
}

// ownedNAL returns an independent NAL buffer. AUs can be queued for viewers
// while the reader continues, so they must not alias a.buf.
func (a *AUReader) ownedNAL(nal []byte) ([]byte, error) {
	if len(nal) > a.nalLimit() {
		return nil, fmt.Errorf("NAL unit exceeds %d bytes", a.nalLimit())
	}
	return append([]byte(nil), nal...), nil
}

func (a *AUReader) compact() {
	// Keep the two bytes needed to recognize a start code split across reads.
	if a.scan > 64*1024 && a.scan >= len(a.buf)/2 {
		a.buf = append([]byte(nil), a.buf[a.scan:]...)
		a.scan = 0
	}
}

func (a *AUReader) readNAL() ([]byte, error) {
	for {
		if !a.synced {
			if i := bytes.Index(a.buf, startCode); i >= 0 {
				a.buf = a.buf[i+3:]
				if len(a.buf) == 0 {
					a.buf = nil
				}
				a.synced = true
				a.scan = 0
				continue
			}
			if a.terminalErr != nil {
				return nil, a.terminalErr
			}
			if len(a.buf) > 2 {
				a.buf = append([]byte(nil), a.buf[len(a.buf)-2:]...)
			}
		} else {
			if a.scan > len(a.buf) {
				a.scan = 0
			}
			a.compact()
			if i := bytes.Index(a.buf[a.scan:], startCode); i >= 0 {
				i += a.scan
				nal := trimTrailingZeros(a.buf[:i])
				a.buf = a.buf[i+3:]
				if len(a.buf) == 0 {
					a.buf = nil
				}
				a.scan = 0
				if len(nal) == 0 {
					continue
				}
				out, err := a.ownedNAL(nal)
				if err != nil {
					return nil, err
				}
				return out, nil
			}
			if len(a.buf) > 2 {
				a.scan = len(a.buf) - 2
			}
			if len(a.buf)-a.scan > a.nalLimit() {
				a.buf = nil
				a.scan = 0
				a.synced = false
				return nil, fmt.Errorf("NAL unit exceeds %d bytes", a.nalLimit())
			}
		}
		if a.terminalErr != nil {
			if a.synced && len(a.buf) > 0 {
				nal := trimTrailingZeros(a.buf)
				a.buf = nil
				a.scan = 0
				if len(nal) > 0 {
					out, err := a.ownedNAL(nal)
					if err != nil {
						return nil, err
					}
					return out, nil
				}
			}
			return nil, a.terminalErr
		}
		a.compact()
		n, err := a.r.Read(a.tmp)
		if n > 0 {
			a.buf = append(a.buf, a.tmp[:n]...)
		}
		if err != nil {
			// Keep any bytes returned with the error and parse them first.
			a.terminalErr = err
		}
	}
}

// Next returns the next complete access unit.
func (a *AUReader) Next() (AU, error) {
	if a.nextErr != nil {
		return nil, a.nextErr
	}
	for {
		nal, err := a.readNAL()
		if err != nil {
			if err == io.EOF && len(a.cur) > 0 && a.curVCL {
				au := a.cur
				a.resetAU()
				a.nextErr = io.EOF
				return au, nil
			}
			a.resetAU()
			return nil, err
		}
		if a.curVCL && startsNewAU(a.codec, nal) {
			if len(nal)+4 > a.auLimit() {
				a.resetAU()
				return nil, fmt.Errorf("access unit exceeds %d bytes", a.auLimit())
			}
			au := a.cur
			a.cur = AU{nal}
			a.curVCL = isVCL(a.codec, nal)
			a.curBytes = len(nal) + 4
			return au, nil
		}
		if a.curBytes+len(nal)+4 > a.auLimit() {
			a.resetAU()
			return nil, fmt.Errorf("access unit exceeds %d bytes", a.auLimit())
		}
		a.cur = append(a.cur, nal)
		a.curBytes += len(nal) + 4
		if isVCL(a.codec, nal) {
			a.curVCL = true
		}
	}
}

// ParamCache remembers the latest parameter sets (SPS/PPS, and VPS for H.265)
// and inserts them before keyframes that lack them.
type ParamCache struct {
	Codec string
	VPS   []byte
	SPS   []byte
	PPS   []byte
}

func updateParameter(dst *[]byte, nal []byte) {
	// Frames may still reference the old slice, so replace it rather than
	// reusing its backing array when the parameter set changes.
	if !bytes.Equal(*dst, nal) {
		*dst = append([]byte(nil), nal...)
	}
}

// Update stores parameter sets found in au.
func (p *ParamCache) Update(au AU) {
	for _, nal := range au {
		t := NALType(p.Codec, nal)
		if p.Codec == "h265" {
			switch t {
			case 32:
				updateParameter(&p.VPS, nal)
			case 33:
				updateParameter(&p.SPS, nal)
			case 34:
				updateParameter(&p.PPS, nal)
			}
		} else {
			switch t {
			case 7:
				updateParameter(&p.SPS, nal)
			case 8:
				updateParameter(&p.PPS, nal)
			}
		}
	}
}

// Ready reports whether all required parameter sets are known.
func (p *ParamCache) Ready() bool {
	if p.Codec == "h265" {
		return p.VPS != nil && p.SPS != nil && p.PPS != nil
	}
	return p.SPS != nil && p.PPS != nil
}

func requiredParameterNAL(codec string, nal []byte) bool {
	t := NALType(codec, nal)
	if codec == "h265" {
		return t >= 32 && t <= 34
	}
	return t == 7 || t == 8
}

// Fix updates the cache and returns keyframes with a canonical VPS/SPS/PPS
// prefix. Existing parameter NALs are removed from the original AU first, so
// partially present sets are completed without duplicates.
func (p *ParamCache) Fix(au AU) AU {
	p.Update(au)
	if !IsKeyframe(p.Codec, au) || !p.Ready() {
		return au
	}
	out := make(AU, 0, len(au)+3)
	if p.Codec == "h265" {
		out = append(out, p.VPS)
	}
	out = append(out, p.SPS, p.PPS)
	for _, nal := range au {
		if !requiredParameterNAL(p.Codec, nal) {
			out = append(out, nal)
		}
	}
	return out
}
