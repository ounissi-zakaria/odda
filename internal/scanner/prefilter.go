package scanner

// See ADR-0052.
type acDFA struct {
	next  []int32
	out   [][]int32
	first [4]uint64
	base  int
	count int
}

type acBuilder struct {
	trans [][]int32
	outs  [][]int32
	ids   map[string]int32
}

func newACBuilder() *acBuilder {
	return &acBuilder{trans: [][]int32{newTransRow()}, outs: [][]int32{nil}, ids: map[string]int32{}}
}

func (b *acBuilder) add(lit string) int32 {
	if id, ok := b.ids[lit]; ok {
		return id
	}
	id := int32(len(b.ids))
	b.ids[lit] = id
	var s int32
	for i := 0; i < len(lit); i++ {
		c := lit[i]
		if b.trans[s][c] < 0 {
			b.trans[s][c] = int32(len(b.trans))
			b.trans = append(b.trans, newTransRow())
			b.outs = append(b.outs, nil)
		}
		s = b.trans[s][c]
	}
	b.outs[s] = append(b.outs[s], id)
	return id
}

func (b *acBuilder) build(base int) *acDFA {
	n := int32(len(b.trans))
	fail := make([]int32, n)
	queue := make([]int32, 0, n)
	for c := int32(0); c < 256; c++ {
		s := b.trans[0][c]
		if s < 0 {
			b.trans[0][c] = 0
			continue
		}
		queue = append(queue, s)
	}
	for head := 0; head < len(queue); head++ {
		r := queue[head]
		for c := int32(0); c < 256; c++ {
			s := b.trans[r][c]
			if s < 0 {
				continue
			}
			f := fail[r]
			for b.trans[f][c] < 0 {
				f = fail[f]
			}
			fail[s] = b.trans[f][c]
			if o := b.outs[fail[s]]; len(o) > 0 {
				b.outs[s] = append(append([]int32(nil), b.outs[s]...), o...)
			}
			queue = append(queue, s)
		}
	}
	d := &acDFA{next: make([]int32, 0, int(n)*256), out: b.outs, base: base, count: len(b.ids)}
	for s := int32(0); s < n; s++ {
		for c := int32(0); c < 256; c++ {
			t := b.trans[s][c]
			if t < 0 {
				f := fail[s]
				for b.trans[f][c] < 0 {
					f = fail[f]
				}
				t = b.trans[f][c]
			}
			d.next = append(d.next, t)
			if s == 0 && t != 0 {
				d.first[c>>6] |= 1 << (c & 63)
			}
		}
	}
	return d
}

func newTransRow() []int32 {
	row := make([]int32, 256)
	for i := range row {
		row[i] = -1
	}
	return row
}

func (d *acDFA) scan(text string, present []bool) {
	if len(text) == 0 {
		return
	}
	var s int32
	next := d.next
	first := &d.first
	for i := 0; i < len(text); i++ {
		b := text[i]
		if s == 0 && first[b>>6]&(1<<(b&63)) == 0 {
			continue
		}
		s = next[s<<8|int32(b)]
		if o := d.out[s]; o != nil {
			for _, id := range o {
				present[d.base+int(id)] = true
			}
		}
	}
}
