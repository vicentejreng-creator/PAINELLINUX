package main

import (
	"bufio"
	"errors"
	"io"
	"math/bits"
)

// O Windows Explorer comprime arquivos com mais de 2 GB em Deflate64, que a
// biblioteca do Go não lê. É o Deflate comum com janela de 64 KB e dois códigos a
// mais de distância.

var errInflate = errors.New("dados comprimidos inválidos")

func newInflate64(r io.Reader) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(inflate64(r, pw)) }()
	return pr
}

const fastBits = 10

type huff struct {
	count [16]int
	syms  []int
	fast  [1 << fastBits]uint16 // símbolo<<4 | tamanho, para os códigos curtos
}

func newHuff(lens []int) (*huff, error) {
	h := &huff{syms: make([]int, len(lens))}
	for _, l := range lens {
		h.count[l]++
	}
	h.count[0] = 0
	var offs, next [16]int
	left, code := 1, 0
	for l := 1; l < 16; l++ {
		if left = left<<1 - h.count[l]; left < 0 {
			return nil, errInflate
		}
		offs[l] = offs[l-1] + h.count[l-1]
		code = (code + h.count[l-1]) << 1
		next[l] = code
	}
	for s, l := range lens {
		if l == 0 {
			continue
		}
		h.syms[offs[l]] = s
		offs[l]++
		if l <= fastBits {
			for i := int(bits.Reverse16(uint16(next[l])) >> (16 - l)); i < 1<<fastBits; i += 1 << l {
				h.fast[i] = uint16(s<<4 | l)
			}
		}
		next[l]++
	}
	return h, nil
}

type inflater struct {
	r   *bufio.Reader
	w   io.Writer
	buf uint64
	n   int
	win [1 << 16]byte
	pos int
	all int64
}

func (d *inflater) fill() {
	for d.n <= 56 {
		b, err := d.r.ReadByte()
		if err != nil {
			return
		}
		d.buf |= uint64(b) << d.n
		d.n += 8
	}
}

func (d *inflater) take(n int) (int, error) {
	if d.n < n {
		if d.fill(); d.n < n {
			return 0, io.ErrUnexpectedEOF
		}
	}
	v := int(d.buf & (1<<n - 1))
	d.buf >>= n
	d.n -= n
	return v, nil
}

func (d *inflater) sym(h *huff) (int, error) {
	if d.n < 15 {
		d.fill()
	}
	if e := h.fast[d.buf&(1<<fastBits-1)]; e != 0 {
		_, err := d.take(int(e & 15))
		return int(e >> 4), err
	}
	code, first, index := 0, 0, 0
	for l := 1; l < 16; l++ {
		b, err := d.take(1)
		if err != nil {
			return 0, err
		}
		code |= b
		if c := h.count[l]; code-c < first {
			return h.syms[index+code-first], nil
		} else {
			index += c
			first = (first + c) << 1
		}
		code <<= 1
	}
	return 0, errInflate
}

func (d *inflater) put(b byte) error {
	d.win[d.pos] = b
	d.pos++
	d.all++
	if d.pos == len(d.win) {
		d.pos = 0
		_, err := d.w.Write(d.win[:])
		return err
	}
	return nil
}

func inflate64(r io.Reader, w io.Writer) error {
	d := &inflater{r: bufio.NewReaderSize(r, 64<<10), w: w}
	for last := 0; last == 0; {
		var err error
		if last, err = d.take(1); err != nil {
			return err
		}
		kind, err := d.take(2)
		if err != nil {
			return err
		}
		switch kind {
		case 0:
			err = d.stored()
		case 1:
			err = d.block(fixedLit, fixedDist)
		case 2:
			var lit, dist *huff
			if lit, dist, err = d.tables(); err == nil {
				err = d.block(lit, dist)
			}
		default:
			err = errInflate
		}
		if err != nil {
			return err
		}
	}
	_, err := w.Write(d.win[:d.pos])
	return err
}

func (d *inflater) stored() error {
	if _, err := d.take(d.n & 7); err != nil {
		return err
	}
	n, err := d.take(16)
	if err != nil {
		return err
	}
	if inv, err := d.take(16); err != nil || inv != n^0xffff {
		return errInflate
	}
	for ; n > 0; n-- {
		b, err := d.take(8)
		if err != nil {
			return err
		}
		if err := d.put(byte(b)); err != nil {
			return err
		}
	}
	return nil
}

var fixedLit, fixedDist = func() (*huff, *huff) {
	lit, dist := make([]int, 288), make([]int, 32)
	for i := range lit {
		switch {
		case i < 144:
			lit[i] = 8
		case i < 256:
			lit[i] = 9
		case i < 280:
			lit[i] = 7
		default:
			lit[i] = 8
		}
	}
	for i := range dist {
		dist[i] = 5
	}
	a, _ := newHuff(lit)
	b, _ := newHuff(dist)
	return a, b
}()

func (d *inflater) tables() (*huff, *huff, error) {
	head, err := d.take(14)
	if err != nil {
		return nil, nil, err
	}
	nlit, ndist, nlen := head&31+257, head>>5&31+1, head>>10+4
	if nlit > 286 {
		return nil, nil, errInflate
	}
	lens := make([]int, 19)
	for _, i := range []int{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15}[:nlen] {
		if lens[i], err = d.take(3); err != nil {
			return nil, nil, err
		}
	}
	h, err := newHuff(lens)
	if err != nil {
		return nil, nil, err
	}
	lens = lens[:0]
	for len(lens) < nlit+ndist {
		s, err := d.sym(h)
		if err != nil {
			return nil, nil, err
		}
		if s < 16 {
			lens = append(lens, s)
			continue
		}
		v, base, extra := 0, 3, s-14
		if s == 16 {
			if len(lens) == 0 {
				return nil, nil, errInflate
			}
			v = lens[len(lens)-1]
		} else if s == 18 {
			base, extra = 11, 7
		}
		n, err := d.take(extra)
		if err != nil {
			return nil, nil, err
		}
		for n += base; n > 0; n-- {
			lens = append(lens, v)
		}
	}
	if len(lens) != nlit+ndist {
		return nil, nil, errInflate
	}
	lit, err := newHuff(lens[:nlit])
	if err != nil {
		return nil, nil, err
	}
	dist, err := newHuff(lens[nlit:])
	return lit, dist, err
}

func (d *inflater) block(lit, dist *huff) error {
	for {
		s, err := d.sym(lit)
		if err != nil {
			return err
		}
		if s < 256 {
			if err := d.put(byte(s)); err != nil {
				return err
			}
			continue
		}
		if s == 256 {
			return nil
		}
		// Tamanho: 257 a 264 valem 3 a 10; depois, quatro códigos por bit extra.
		n, extra := s-254, 0
		if s == 285 {
			n, extra = 3, 16
		} else if s > 285 {
			return errInflate
		} else if s > 264 {
			extra = (s - 261) >> 2
			n = (4+(s-265)&3)<<extra + 3
		}
		x, err := d.take(extra)
		if err != nil {
			return err
		}
		n += x
		if s, err = d.sym(dist); err != nil {
			return err
		}
		back := s + 1
		if s > 3 {
			extra = s>>1 - 1
			if x, err = d.take(extra); err != nil {
				return err
			}
			back = (2+s&1)<<extra + 1 + x
		}
		if int64(back) > d.all {
			return errInflate
		}
		for ; n > 0; n-- {
			if err := d.put(d.win[(d.pos-back)&(len(d.win)-1)]); err != nil {
				return err
			}
		}
	}
}
