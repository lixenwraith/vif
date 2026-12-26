package cave

import (
	"cmp"
	"hash/fnv"
	"math"
	"strconv"
	"testing"
)

// shapes are the configurations the property tests sweep: a terminal's cave, a
// short and rough one, a long gentle one and a tight one at its limits, then jagged
// ones: the cave scenario's on a terminal, on its smallest map and on a phone held
// upright, a tall rough one whose band snakes, and a tight one at its limits
var shapes = []Config{
	{Height: 40, MinGap: 8, MaxGap: 22, MinWall: 2, Wavelength: 48, Detail: 1, Ramp: 80},
	{Height: 24, MinGap: 6, MaxGap: 12, MinWall: 1, Wavelength: 16, Detail: 2, Ramp: 10},
	{Height: 60, MinGap: 12, MaxGap: 40, MinWall: 3, Wavelength: 200, Swing: 9, Detail: 0, Ramp: 0},
	{Height: 7, MinGap: 3, MaxGap: 5, MinWall: 1, Wavelength: 1, Swing: 40, Detail: 1, Ramp: 3},
	{Height: 40, MinGap: 9, MaxGap: 36, MinWall: 2, Wavelength: 64, Swing: 9, Ramp: 96, Octaves: 4},
	{Height: 18, MinGap: 9, MaxGap: 36, MinWall: 2, Wavelength: 64, Swing: 9, Ramp: 96, Octaves: 4},
	{Height: 90, MinGap: 9, MaxGap: 2000, MinWall: 2, Wavelength: 64, Ramp: 96, Octaves: 4, Reach: 27},
	{Height: 120, MinGap: 9, MaxGap: 36, MinWall: 2, Wavelength: 64, Swing: 9, Detail: 2, Ramp: 0, Octaves: MaxOctaves},
	{Height: 13, MinGap: 5, MaxGap: 40, MinWall: 1, Wavelength: 8, Detail: 1, Ramp: 3, Octaves: 3},
}

// Every column leaves the min gap, and the walls keep their min rows in the cave
// proper: past an open mouth's ramp, and up to an opening to no rock
func FuzzAColumnKeepsItsWallsAndGap(f *testing.F) {
	for seed, s := range shapes {
		f.Add(uint64(seed), s.Height, s.MinGap, s.MaxGap, s.MinWall, s.Wavelength, s.Swing, s.Detail, s.Ramp, s.Octaves, s.Reach, 0, int64(0), 0, 0)
		f.Add(uint64(seed), s.Height, s.MinGap, s.MaxGap, s.MinWall, s.Wavelength, s.Swing, s.Detail, s.Ramp, s.Octaves, s.Reach, 0, int64(0), s.MinGap*(seed%2), 8)
		f.Add(uint64(seed), s.Height, s.MinGap, s.MaxGap, s.MinWall, s.Wavelength, s.Swing, s.Detail, s.Ramp, s.Octaves, s.Reach, 7*seed+1, int64(0), s.MinGap*(seed%2), 8*(seed%2))
	}
	f.Add(^uint64(0), 40, 8, 22, 2, MaxWavelength, 1, 1, 0, 0, 0, 0, int64(1)<<40, 0, 0)
	f.Add(^uint64(0), 40, 8, 1<<20, 2, MaxWavelength, 1, 1, 0, MaxOctaves, 0, 0, int64(1)<<40, 0, 1)
	f.Add(^uint64(0), 40, 8, 1<<20, 2, MaxWavelength, 1, 1, 0, MaxOctaves, 1, 0, int64(1)<<40, 0, 1)
	f.Fuzz(func(t *testing.T, seed uint64, height, minGap, maxGap, minWall, wavelength, swing, detail, ramp, octaves, reach, mouth int, from int64, openGap, openRamp int) {
		c := Config{Seed: seed, Height: height, MinGap: minGap, MaxGap: maxGap, MinWall: minWall,
			Wavelength: wavelength, Swing: swing, Detail: detail, Ramp: ramp, Octaves: octaves, Reach: reach, Mouth: mouth}
		if openRamp != 0 {
			c.Open = Opening{At: from + int64(wavelength), Gap: openGap, Ramp: openRamp}
		}
		if c.Validate() != nil || height > 1<<12 || ramp > 1<<20 || mouth > 1<<20 || openRamp > 1<<20 || from < 0 || from > 1<<50 {
			t.Skip()
		}
		for i := from; i < from+int64(4*wavelength+mouth+ramp+openRamp+8); i++ {
			col := c.At(i)
			walled := (mouth == 0 || i >= int64(mouth+ramp)) && (openRamp == 0 || openGap > 0 || i <= c.Open.At)
			if gap := height - col.Top - col.Bottom; walled && (col.Top < minWall || col.Bottom < minWall) || gap < minGap {
				t.Fatalf("%+v column %d = %+v: walls under %d or gap %d under %d", c, i, col, minWall, gap, minGap)
			}
		}
	})
}

// An opening leaves every column up to its own as the cave had it, and past its ramp
// holds its gap centered: no rock, or the gap it names
func TestAnOpeningKeepsTheCaveBeforeItAndHoldsItsGapPast(t *testing.T) {
	for _, s := range shapes {
		for _, gap := range []int{0, s.MinGap} {
			s.Seed = 7
			c := s
			c.Open = Opening{At: int64(s.Ramp) + 40, Gap: gap, Ramp: 16}
			if err := c.Validate(); err != nil {
				t.Fatalf("%+v: %v", c, err)
			}
			want := cmp.Or(gap, s.Height)
			for i := range c.Open.At + 80 {
				col := c.At(i)
				if i <= c.Open.At && col != s.At(i) ||
					i >= c.Open.At+16 && (col.Top != (s.Height-want)/2 || s.Height-col.Top-col.Bottom != want) {
					t.Fatalf("%+v column %d = %+v, the cave's %+v, want a gap of %d past column %d", c, i, col, s.At(i), want, c.Open.At+16)
				}
			}
		}
	}
}

// No length runs past MaxLength nor a height below none, whatever the sums a check
// takes of them come to, and a cave with every length at it keeps its walls and gap at
// the last column a scroll reaches
func TestACavesLengthsAreBounded(t *testing.T) {
	for i, past := range []func(c *Config, n int){
		func(c *Config, n int) { c.Height = n },
		func(c *Config, n int) { c.MinWall = n },
		func(c *Config, n int) { c.MinGap, c.MaxGap = n, n },
		func(c *Config, n int) { c.MaxGap = n },
		func(c *Config, n int) { c.Swing = n },
		func(c *Config, n int) { c.Detail = n },
		func(c *Config, n int) { c.Ramp = n },
		func(c *Config, n int) { c.Reach = n },
		func(c *Config, n int) { c.Mouth = n },
		func(c *Config, n int) { c.Open = Opening{Gap: n, Ramp: 1} },
		func(c *Config, n int) { c.Open = Opening{Ramp: n} },
	} {
		for _, n := range []int{math.MinInt, math.MinInt / 2, MaxLength + 1, math.MaxInt/2 + 1, math.MaxInt} {
			c := Config{Height: MaxLength, MinGap: 1, MaxGap: MaxLength, MinWall: 1, Wavelength: 8, Octaves: 2}
			if past(&c, n); c.Validate() == nil {
				t.Errorf("length %d of %d is taken: %+v", i, n, c)
			}
		}
	}
	const l = MaxLength
	for _, c := range []Config{
		{Height: l, MinGap: 5, MaxGap: l - 6, MinWall: 3, Wavelength: MaxWavelength, Swing: l, Detail: l / 8, Ramp: l},
		{Height: l, MinGap: 5, MaxGap: l, MinWall: 3, Wavelength: MaxWavelength, Swing: l, Detail: l / 8, Ramp: l, Octaves: MaxOctaves, Reach: l, Mouth: l,
			Open: Opening{At: 3 * l, Gap: l, Ramp: l}},
	} {
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		for _, from := range []int64{2*l + 1, 3 * l, 3*l + l/2, 5 * l, MaxColumn} {
			for i := from; i < from+MaxWavelength; i += 97 {
				if col := c.At(i); col.Top < c.MinWall || col.Bottom < c.MinWall || c.Height-col.Top-col.Bottom < c.MinGap {
					t.Fatalf("%+v column %d = %+v", c, i, col)
				}
			}
		}
	}
}

// A mouth of open map holds no rock, its jagged median included, and past its ramp
// changes no column of the cave without it
func TestAMouthIsOpenMapAndChangesNoColumnPastItsRamp(t *testing.T) {
	for _, s := range shapes {
		for _, mouth := range []int{1, jaggedMedian, 120} {
			s.Seed = 7
			c := s
			c.Mouth = mouth
			if err := c.Validate(); err != nil {
				t.Fatalf("%+v: %v", c, err)
			}
			past := int64(mouth + s.Ramp + jaggedMedian)
			for i := range past + 200 {
				if col := c.At(i); i < int64(mouth) && col != (Column{}) || i >= past && col != s.At(i) {
					t.Fatalf("%+v column %d = %+v, the cave's %+v: want no rock before column %d and the cave's from %d", c, i, col, s.At(i), mouth, past)
				}
			}
		}
	}
}

// A snaking wall's bound is the smoothstep's steepest slope over each channel's
// swing, plus a row for each floor taken
func TestAWallClimbsNoSteeperThanItsWavelengthAllows(t *testing.T) {
	for _, s := range shapes {
		if s.Octaves > 0 {
			continue
		}
		gapSwing := s.MaxGap - s.MinGap - 2*s.Detail
		centerSwing := s.Height - 2*s.MinWall - s.MinGap - 2*s.Detail
		if s.Swing > 0 {
			centerSwing = min(centerSwing, 2*s.Swing)
		}
		bound := (3*(gapSwing+centerSwing)+2*s.Wavelength-1)/(2*s.Wavelength) + 2
		if s.Detail > 0 {
			bound += (3*(s.Detail+1)+2*roughWavelength-1)/(2*roughWavelength) + 1
		}
		for seed := range uint64(64) {
			s.Seed = seed
			prev := s.At(int64(s.Ramp))
			for i := int64(s.Ramp) + 1; i < int64(s.Ramp+6*s.Wavelength); i++ {
				col := s.At(i)
				if d := max(abs(col.Top-prev.Top), abs(col.Bottom-prev.Bottom)); d > bound {
					t.Fatalf("%+v: column %d steps %d rows, bound %d", s, i, d, bound)
				}
				prev = col
			}
		}
	}
}

// A ship of a row, and a row to spare, passes from every column into the next
func TestEveryCaveCanBeFlown(t *testing.T) {
	const ship = 1
	for _, s := range shapes {
		for seed := range uint64(64) {
			s.Seed = seed
			prev := s.At(0)
			for i := int64(1); i < 4000; i++ {
				col := s.At(i)
				if overlap := min(s.Height-prev.Bottom, s.Height-col.Bottom) - max(prev.Top, col.Top); overlap < ship+1 {
					t.Fatalf("%+v: columns %d and %d share %d open rows", s, i-1, i, overlap)
				}
				prev = col
			}
		}
	}
}

// Over sixteen long runs a jagged cave's gap reaches both ends of its range, its
// rough rock aside: the min gap where both walls reach in, or what their reach
// leaves of the band, and all the walls leave where neither does
func TestAJaggedCaveSpansItsGapRange(t *testing.T) {
	for _, s := range shapes {
		if s.Octaves == 0 {
			continue
		}
		low := s.MinGap + 2*s.Detail
		if s.Reach > 0 {
			low = max(low, s.widest()-2*s.Reach)
		}
		narrowest, widest := s.Height, 0
		for seed := range uint64(16) {
			s.Seed = seed
			for i := int64(s.Ramp); i < int64(s.Ramp)+4000; i++ {
				col := s.At(i)
				narrowest, widest = min(narrowest, s.Height-col.Top-col.Bottom), max(widest, s.Height-col.Top-col.Bottom)
			}
		}
		if narrowest > low || widest < s.widest()-2*s.Detail {
			t.Fatalf("%+v: gaps from %d to %d, want %d to %d", s, narrowest, widest, low, s.widest())
		}
	}
}

// A jagged wall reaches at most Reach rows into its band: the cave scenario's walls
// keep at most 29 rows on a map of any height, so a taller map opens every row it
// adds, and over a long run each wall reaches that deep
func TestAJaggedWallReachesAtMostItsReach(t *testing.T) {
	for _, height := range []int{41, 50, 60, 90, 250} {
		c := Config{Height: height, MinGap: 9, MaxGap: 2000, MinWall: 2, Wavelength: 64, Ramp: 96, Octaves: 4, Reach: 27}
		deepest := c.MinWall + c.Reach
		var top, bottom int
		for seed := range uint64(16) {
			c.Seed = seed
			for i := int64(c.Ramp); i < int64(c.Ramp)+4000; i++ {
				col := c.At(i)
				if col.Top > deepest || col.Bottom > deepest {
					t.Fatalf("%d rows: column %d = %+v, want walls of at most %d rows", height, i, col, deepest)
				}
				top, bottom = max(top, col.Top), max(bottom, col.Bottom)
			}
		}
		if top != deepest || bottom != deepest {
			t.Fatalf("%d rows: the walls reach %d and %d rows deep, want %d", height, top, bottom, deepest)
		}
	}
}

// A reach of all the room the min gap leaves, or more, lays the cave it laid with
// none: the cave scenario's reach leaves its caves up to 40 rows as they were
func TestAReachPastItsRoomChangesNoColumn(t *testing.T) {
	for _, height := range []int{18, 30, 40} {
		uncapped := Config{Seed: 11, Height: height, MinGap: 9, MaxGap: 2000, MinWall: 2, Wavelength: 64, Ramp: 96, Octaves: 4}
		capped := uncapped
		capped.Reach = 27
		for i := range int64(4000) {
			if a, b := capped.At(i), uncapped.At(i); a != b {
				t.Fatalf("%d rows: column %d = %+v with the reach, %+v without", height, i, a, b)
			}
		}
	}
}

// A jagged wall's median leaves next to no bump or notch of jaggedMedian columns or
// fewer where its noise holds none, its finest octave wider than the median and no
// rough rock laid: a wall's floor flickers so where its noise turns, about one run in
// forty, and the median leaves under one in five thousand
func TestAJaggedWallHoldsNoNarrowBump(t *testing.T) {
	for _, s := range shapes {
		if s.Octaves == 0 || s.Detail > 0 || s.Wavelength>>(s.Octaves-1) <= 2*jaggedMedian {
			continue
		}
		runs, narrow := 0, 0
		for seed := range uint64(64) {
			s.Seed = seed
			var tops, bottoms []int
			for i := range int64(4000) {
				col := s.At(i)
				tops, bottoms = append(tops, col.Top), append(bottoms, col.Bottom)
			}
			for _, wall := range [][]int{tops, bottoms} {
				// prev, run and length are the run before this one, this one and its length
				prev, run, length := -1, wall[0], 0
				for _, v := range wall {
					if v == run {
						length++
						continue
					}
					if prev >= 0 {
						runs++
						if (run > prev) == (run > v) && length <= jaggedMedian {
							narrow++
						}
					}
					prev, run, length = run, v, 1
				}
			}
		}
		if narrow*5000 > runs {
			t.Fatalf("%+v: %d of %d wall runs are a bump or notch of %d columns or fewer", s, narrow, runs, jaggedMedian)
		}
	}
}

// The digest pins the profile itself: a change to it moves every recorded cave
func TestAColumnIsFixedByItsIndexAndSeed(t *testing.T) {
	h := fnv.New64a()
	for seed, s := range shapes {
		s.Seed = uint64(seed) * 0x9e3779b97f4a7c15
		for i := range int64(500) {
			col := s.At(i)
			b := strconv.AppendInt(nil, int64(col.Top), 10)
			h.Write(append(strconv.AppendInt(append(b, ','), int64(col.Bottom), 10), ';'))
		}
	}
	if got, want := h.Sum64(), uint64(0xed7b0d861474d7f6); got != want {
		t.Fatalf("profile digest %#x, want %#x", got, want)
	}
}

func abs(v int) int { return max(v, -v) }
