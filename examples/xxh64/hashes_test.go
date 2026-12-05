package xxh64

// hashesWant is what github.com/cespare/xxhash/v2 gives for hashes. The bench
// module's TestHashes has the same code and number.
const hashesWant = 0x7eb404ae4952bf1

// hashes returns a hash of the hashes of everything from 0 to 300 bytes, at
// 8 alignments, with 4 seeds.
func hashes() uint64 {
	data := testData(308)
	all := New()
	for _, seed := range []uint64{0, 1, 1 << 63, 0x9e3779b185ebca87} {
		for start := range 8 {
			for n := range 301 {
				d := NewWithSeed(seed)
				d.Write(data[start : start+n])
				all.Write(d.Sum(nil))
			}
		}
	}
	return all.Sum64()
}
