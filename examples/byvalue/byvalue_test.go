package byvalue

import (
	"math"
	"runtime"
	"sync"
	"testing"
	"unsafe"
)

func requireZig(t testing.TB) {
	t.Helper()
	if !Available() {
		t.Skip("zigo does not support this platform")
	}
}

type (
	echo[T any] func(int32, T, float64) T
	late[T any] func(a int64, b int8, c, d, e, f, g, h int64, i float64, j float32, k, l, m, n, o, p float64, v T, q int16, w T, r float32) T
)

// check passes v and w to the functions for their type, and compares what
// they return. They return zero if any of their arguments are wrong.
func check[T comparable](t *testing.T, name string, v, w T, echo echo[T], late late[T]) {
	t.Helper()
	for _, x := range []T{v, w} {
		if got := echo(-7, x, 1.5); got != x {
			t.Errorf("%s: echo(%+v) returned %+v", name, x, got)
		}
	}
	for _, q := range []int16{9, -9} {
		want := v
		if q < 0 {
			want = w
		}
		if got := late(1, -2, 3, 4, 5, 6, 7, 8, 1.5, 2.5, 3.5, 4.5, 5.5, 6.5, 7.5, 8.5, v, q, w, 9.5); got != want {
			t.Errorf("%s: late(%+v, %d, %+v) returned %+v", name, v, q, w, got)
		}
	}
	var zero T
	if got := echo(7, v, 1.5); got != zero {
		t.Errorf("%s: echo does not check its arguments", name)
	}
}

// checkStore is check for a function that returns through a pointer.
func checkStore[T comparable](t *testing.T, name string, v, w T, store func(unsafe.Pointer, T, int16, T, float64)) {
	t.Helper()
	for _, q := range []int16{9, -9} {
		want := v
		if q < 0 {
			want = w
		}
		var got T
		if store(unsafe.Pointer(&got), v, q, w, 1.5); got != want {
			t.Errorf("%s: store(%+v, %d, %+v) stored %+v", name, v, q, w, got)
		}
	}
}

// Structs of every kind that platforms have rules for arrive unchanged, both
// ways, in C and in Zig, whether or not registers are left for them.
func TestStructs(t *testing.T) {
	requireZig(t)
	check(t, "C F1", F1{1.5}, F1{-2.5}, CEchoF1, CLateF1)
	check(t, "C F2", F2{1, 2}, F2{-3, 4.5}, CEchoF2, CLateF2)
	check(t, "C F3", F3{1, 2, 3}, F3{4, -5, 6}, CEchoF3, CLateF3)
	check(t, "C F4", F4{1, 2, 3, 4}, F4{5, 6, -7, 8}, CEchoF4, CLateF4)
	check(t, "C F5", F5{[5]float32{1, 2, 3, 4, 5}}, F5{[5]float32{6, 7, 8, 9, -10}}, CEchoF5, CLateF5)
	check(t, "C D1", D1{1e300}, D1{-2}, CEchoD1, CLateD1)
	check(t, "C D2", D2{1, 2}, D2{3, -4}, CEchoD2, CLateD2)
	check(t, "C D3", D3{1, 2, 3}, D3{4, 5, -6}, CEchoD3, CLateD3)
	check(t, "C D4", D4{[4]float64{1, 2, 3, 4}}, D4{[4]float64{5, 6, 7, -8}}, CEchoD4, CLateD4)
	check(t, "C FD", FD{1.5, 1e300}, FD{-2, 3}, CEchoFD, CLateFD)
	check(t, "C DI", DI{1.5, 1 << 60}, DI{-2, -3}, CEchoDI, CLateDI)
	check(t, "C ID", ID{1 << 60, 1.5}, ID{-2, -3}, CEchoID, CLateID)
	check(t, "C FI", FI{1.5, -7}, FI{2, 1 << 30}, CEchoFI, CLateFI)
	check(t, "C IFF", IFF{-7, 1.5, 2}, IFF{1 << 30, -3, 4}, CEchoIFF, CLateIFF)
	check(t, "C I1", int32(-7), int32(1<<30), CEchoI1, CLateI1)
	check(t, "C I2", I2{1 << 60, -2}, I2{3, 4}, CEchoI2, CLateI2)
	check(t, "C I3", I3{1, -2, 1 << 60}, I3{4, 5, 6}, CEchoI3, CLateI3)
	check(t, "C Bytes3", Bytes3{[3]uint8{1, 2, 255}}, Bytes3{[3]uint8{4, 5, 6}}, CEchoBytes3, CLateBytes3)
	check(t, "C Bytes12", Bytes12{[12]uint8{0: 1, 7: 2, 8: 3, 11: 255}}, Bytes12{[12]uint8{0: 5, 11: 6}}, CEchoBytes12, CLateBytes12)
	check(t, "C Shorts5", Shorts5{[5]int16{1, -2, 3, -4, 5}}, Shorts5{[5]int16{6, 7, 8, 9, -10}}, CEchoShorts5, CLateShorts5)
	check(t, "C Big", Big{[9]int64{0: 1, 8: -2}}, Big{[9]int64{0: 3, 8: 4}}, CEchoBig, CLateBig)
	check(t, "C Mixed", Mixed{255, 1.5, 65535, true}, Mixed{1, -2, 3, false}, CEchoMixed, CLateMixed)
	check(t, "C Matrix", Matrix{[2][2]float32{{1, 2}, {3, 4}}}, Matrix{[2][2]float32{{5, 6}, {7, -8}}}, CEchoMatrix, CLateMatrix)
	check(t, "C Nested", Nested{F2{1, 2}, [1]F2{{3, 4}}}, Nested{F2{5, 6}, [1]F2{{7, -8}}}, CEchoNested, CLateNested)
	check(t, "C Deep", Deep{Mixed{1, 2.5, 3, true}, I1{-4}, [2]Bytes3{{[3]uint8{5, 6, 7}}, {[3]uint8{8, 9, 10}}}}, Deep{Mixed{11, -12, 13, false}, I1{14}, [2]Bytes3{}}, CEchoDeep, CLateDeep)
	check(t, "Zig F1", ZF1{1.5}, ZF1{-2.5}, ZigEchoF1, ZigLateF1)
	checkStore(t, "Zig F1", ZF1{1.5}, ZF1{-2.5}, ZigStoreF1)
	check(t, "Zig F2", ZF2{1, 2}, ZF2{-3, 4.5}, ZigEchoF2, ZigLateF2)
	checkStore(t, "Zig F2", ZF2{1, 2}, ZF2{-3, 4.5}, ZigStoreF2)
	check(t, "Zig F3", ZF3{1, 2, 3}, ZF3{4, -5, 6}, ZigEchoF3, ZigLateF3)
	checkStore(t, "Zig F3", ZF3{1, 2, 3}, ZF3{4, -5, 6}, ZigStoreF3)
	check(t, "Zig F4", ZF4{1, 2, 3, 4}, ZF4{5, 6, -7, 8}, ZigEchoF4, ZigLateF4)
	checkStore(t, "Zig F4", ZF4{1, 2, 3, 4}, ZF4{5, 6, -7, 8}, ZigStoreF4)
	checkStore(t, "Zig F5", ZF5{[5]float32{1, 2, 3, 4, 5}}, ZF5{[5]float32{6, 7, 8, 9, -10}}, ZigStoreF5)
	check(t, "Zig D1", ZD1{1e300}, ZD1{-2}, ZigEchoD1, ZigLateD1)
	checkStore(t, "Zig D1", ZD1{1e300}, ZD1{-2}, ZigStoreD1)
	check(t, "Zig D2", ZD2{1, 2}, ZD2{3, -4}, ZigEchoD2, ZigLateD2)
	checkStore(t, "Zig D2", ZD2{1, 2}, ZD2{3, -4}, ZigStoreD2)
	check(t, "Zig D3", ZD3{1, 2, 3}, ZD3{4, 5, -6}, ZigEchoD3, ZigLateD3)
	checkStore(t, "Zig D3", ZD3{1, 2, 3}, ZD3{4, 5, -6}, ZigStoreD3)
	checkStore(t, "Zig D4", ZD4{[4]float64{1, 2, 3, 4}}, ZD4{[4]float64{5, 6, 7, -8}}, ZigStoreD4)
	check(t, "Zig FD", ZFD{1.5, 1e300}, ZFD{-2, 3}, ZigEchoFD, ZigLateFD)
	checkStore(t, "Zig FD", ZFD{1.5, 1e300}, ZFD{-2, 3}, ZigStoreFD)
	check(t, "Zig DI", ZDI{1.5, 1 << 60}, ZDI{-2, -3}, ZigEchoDI, ZigLateDI)
	checkStore(t, "Zig DI", ZDI{1.5, 1 << 60}, ZDI{-2, -3}, ZigStoreDI)
	check(t, "Zig ID", ZID{1 << 60, 1.5}, ZID{-2, -3}, ZigEchoID, ZigLateID)
	checkStore(t, "Zig ID", ZID{1 << 60, 1.5}, ZID{-2, -3}, ZigStoreID)
	check(t, "Zig FI", ZFI{1.5, -7}, ZFI{2, 1 << 30}, ZigEchoFI, ZigLateFI)
	checkStore(t, "Zig FI", ZFI{1.5, -7}, ZFI{2, 1 << 30}, ZigStoreFI)
	check(t, "Zig IFF", ZIFF{-7, 1.5, 2}, ZIFF{1 << 30, -3, 4}, ZigEchoIFF, ZigLateIFF)
	checkStore(t, "Zig IFF", ZIFF{-7, 1.5, 2}, ZIFF{1 << 30, -3, 4}, ZigStoreIFF)
	check(t, "Zig I1", int32(-7), int32(1<<30), ZigEchoI1, ZigLateI1)
	checkStore(t, "Zig I1", int32(-7), int32(1<<30), ZigStoreI1)
	check(t, "Zig I2", ZI2{1 << 60, -2}, ZI2{3, 4}, ZigEchoI2, ZigLateI2)
	checkStore(t, "Zig I2", ZI2{1 << 60, -2}, ZI2{3, 4}, ZigStoreI2)
	checkStore(t, "Zig I3", ZI3{1, -2, 1 << 60}, ZI3{4, 5, 6}, ZigStoreI3)
	check(t, "Zig Bytes3", ZBytes3{[3]uint8{1, 2, 255}}, ZBytes3{[3]uint8{4, 5, 6}}, ZigEchoBytes3, ZigLateBytes3)
	checkStore(t, "Zig Bytes3", ZBytes3{[3]uint8{1, 2, 255}}, ZBytes3{[3]uint8{4, 5, 6}}, ZigStoreBytes3)
	check(t, "Zig Bytes12", ZBytes12{[12]uint8{0: 1, 7: 2, 8: 3, 11: 255}}, ZBytes12{[12]uint8{0: 5, 11: 6}}, ZigEchoBytes12, ZigLateBytes12)
	checkStore(t, "Zig Bytes12", ZBytes12{[12]uint8{0: 1, 7: 2, 8: 3, 11: 255}}, ZBytes12{[12]uint8{0: 5, 11: 6}}, ZigStoreBytes12)
	check(t, "Zig Shorts5", ZShorts5{[5]int16{1, -2, 3, -4, 5}}, ZShorts5{[5]int16{6, 7, 8, 9, -10}}, ZigEchoShorts5, ZigLateShorts5)
	checkStore(t, "Zig Shorts5", ZShorts5{[5]int16{1, -2, 3, -4, 5}}, ZShorts5{[5]int16{6, 7, 8, 9, -10}}, ZigStoreShorts5)
	checkStore(t, "Zig Big", ZBig{[9]int64{0: 1, 8: -2}}, ZBig{[9]int64{0: 3, 8: 4}}, ZigStoreBig)
	checkStore(t, "Zig Mixed", ZMixed{255, 1.5, 65535, true}, ZMixed{1, -2, 3, false}, ZigStoreMixed)
	check(t, "Zig Matrix", ZMatrix{[2][2]float32{{1, 2}, {3, 4}}}, ZMatrix{[2][2]float32{{5, 6}, {7, -8}}}, ZigEchoMatrix, ZigLateMatrix)
	checkStore(t, "Zig Matrix", ZMatrix{[2][2]float32{{1, 2}, {3, 4}}}, ZMatrix{[2][2]float32{{5, 6}, {7, -8}}}, ZigStoreMatrix)
	check(t, "Zig Nested", ZNested{ZF2{1, 2}, [1]ZF2{{3, 4}}}, ZNested{ZF2{5, 6}, [1]ZF2{{7, -8}}}, ZigEchoNested, ZigLateNested)
	checkStore(t, "Zig Nested", ZNested{ZF2{1, 2}, [1]ZF2{{3, 4}}}, ZNested{ZF2{5, 6}, [1]ZF2{{7, -8}}}, ZigStoreNested)
	checkStore(t, "Zig Deep", ZDeep{ZMixed{1, 2.5, 3, true}, ZI1{-4}, [2]ZBytes3{{[3]uint8{5, 6, 7}}, {[3]uint8{8, 9, 10}}}}, ZDeep{ZMixed{11, -12, 13, false}, ZI1{14}, [2]ZBytes3{}}, ZigStoreDeep)
}

func TestUnions(t *testing.T) {
	requireZig(t)
	for _, f := range []func(*Number){
		func(n *Number) { *n.D() = -1.5 },
		func(n *Number) { *n.N() = math.MinInt64 + 1 },
		func(n *Number) { *n.F() = [2]float32{1.5, -2} },
	} {
		var v, w Number
		f(&v)
		*w.N() = 3
		check(t, "C Number", v, w, CEchoNumber, CLateNumber)
		check(t, "Zig Number", ZNumber(v), ZNumber(w), ZigEchoNumber, ZigLateNumber)
		checkStore(t, "Zig Number", ZNumber(v), ZNumber(w), ZigStoreNumber)
		check(t, "C Tagged", Tagged{7, v}, Tagged{8, w}, CEchoTagged, CLateTagged)
		check(t, "Zig Tagged", ZTagged{7, ZNumber(v)}, ZTagged{8, ZNumber(w)}, ZigEchoTagged, ZigLateTagged)
		checkStore(t, "Zig Tagged", ZTagged{7, ZNumber(v)}, ZTagged{8, ZNumber(w)}, ZigStoreTagged)
	}
	var a, b Floats
	*a.Two() = [2]float32{1.5, -2}
	*b.Two() = [2]float32{3, 4}
	if *a.One() != 1.5 {
		t.Errorf("a union's members do not share memory: %v", *a.One())
	}
	check(t, "C Floats", a, b, CEchoFloats, CLateFloats)
	check(t, "Zig Floats", ZFloats(a), ZFloats(b), ZigEchoFloats, ZigLateFloats)
	checkStore(t, "Zig Floats", ZFloats(a), ZFloats(b), ZigStoreFloats)
	var c, d Large
	*c.Bytes() = [24]uint8{0: 1, 8: 2, 23: 255}
	*d.D() = 2.5
	check(t, "C Large", c, d, CEchoLarge, CLateLarge)
	checkStore(t, "Zig Large", ZLarge(c), ZLarge(d), ZigStoreLarge)
}

func TestScalars(t *testing.T) {
	requireZig(t)
	for _, v := range []float64{0, math.Copysign(0, -1), 1.5, -1e300, math.Inf(1), math.SmallestNonzeroFloat64} {
		if got := CDouble(v); math.Float64bits(got) != math.Float64bits(v*2) {
			t.Errorf("CDouble(%v) returned %v", v, got)
		}
		if got := CFloat(float32(v)); math.Float32bits(got) != math.Float32bits(float32(v)*2) {
			t.Errorf("CFloat(%v) returned %v", v, got)
		}
		var to float64
		if CStore(&to, v); math.Float64bits(to) != math.Float64bits(v) {
			t.Errorf("CStore(%v) stored %v", v, to)
		}
	}
	if got := CDouble(math.NaN()); !math.IsNaN(got) {
		t.Errorf("CDouble(NaN) returned %v", got)
	}
	if got := CMix(1.5, 2.5, -3, 4, true, 65535); got != 1.5+2.5-3+4+100+65535 {
		t.Errorf("CMix returned %v", got)
	}
	if !CLess(1, 2) || CLess(2, 1) {
		t.Error("CLess is wrong")
	}
	i := int32(-9)
	want := int64(-1 + 255*2 - 3*3 + 65535*4 - 5*5 + math.MaxUint32*6 - 7*7 + 8 - 9*9 - 10*10)
	if got := CMany(-1, 255, -3, 65535, -5, math.MaxUint32, -7, true, unsafe.Pointer(&i), -10); got != want {
		t.Errorf("CMany returned %d, want %d", got, want)
	}
	var n [7]int32
	CManyStores(&n[0], &n[1], &n[2], &n[3], &n[4], &n[5], &n[6])
	if n != [7]int32{1, 2, 3, 4, 5, 6, 7} {
		t.Errorf("CManyStores stored %v", n)
	}
	// low and high swap.
	if got := ZigFlagsOnly(0x1ab2); got != 0x2ab1 {
		t.Errorf("ZigFlagsOnly returned %#x", got)
	}
	if got := ZigFlags(0x1102, 2); got != 0x2201 {
		t.Errorf("ZigFlags returned %#x", got)
	}
	if got := CNegative(Data{Len: 5}); got != -5 {
		t.Errorf("CNegative returned %d", got)
	}
}

// What a struct's pointers refer to does not move, and is not freed, during
// the call, even if it was on a goroutine's stack. Stacks move as they grow.
func TestPointers(t *testing.T) {
	requireZig(t)
	stop := make(chan struct{})
	var load, work sync.WaitGroup
	load.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
			}
		}
	})
	for g := range 8 {
		work.Go(func() {
			for i := range 300 {
				var a, b [3000]byte
				want := int64(0)
				for j := range a {
					a[j], b[j] = byte(i+j), byte(g)
					want += int64(a[j]) + int64(b[j])
				}
				if got := sumDeep(i%10, &a, &b); got != want {
					t.Errorf("summed to %d, want %d", got, want)
					return
				}
				d := CSkip(Data{unsafe.Pointer(&a), 3000}, 100)
				if d.Data != unsafe.Pointer(&a[100]) || d.Len != 2900 {
					t.Errorf("CSkip returned %+v, want %p", d, &a[100])
					return
				}
			}
		})
	}
	work.Wait()
	close(stop)
	load.Wait()
}

//go:noinline
func sumDeep(depth int, a, b *[3000]byte) int64 {
	if depth > 0 {
		var space [1000]byte
		space[depth] = a[0]
		return sumDeep(depth-1, a, b) + int64(space[depth]) - int64(a[0])
	}
	c := CSum(Data{unsafe.Pointer(a), 3000}, Data{unsafe.Pointer(b), 3000})
	if z := ZigSum(ZData{unsafe.Pointer(a), 3000}, ZData{unsafe.Pointer(b), 3000}); z != c {
		return -1
	}
	return c
}

// Blocks need no allocations, unless structs in them have pointers.
func TestAllocations(t *testing.T) {
	requireZig(t)
	if n := testing.AllocsPerRun(100, func() { CMix(1, 2, 3, 4, true, 5) }); n != 0 {
		t.Errorf("a call with floats allocates %v times", n)
	}
	if n := testing.AllocsPerRun(100, func() { CEchoD4(-7, D4{}, 1.5) }); n != 0 {
		t.Errorf("a call with a struct allocates %v times", n)
	}
}

// What Go code passes must be on the heap, even if the block is not, or if it
// is a struct in the block that has the pointer: C code can keep that.
func TestPassedMemory(t *testing.T) {
	requireZig(t)
	for name, f := range map[string]func(){
		"pointers in structs": func() {
			var buf [16]byte
			CSum(Data{unsafe.Pointer(&buf), 16}, Data{unsafe.Pointer(&buf), 16})
		},
	} {
		// The block is too, as there are pointers in it that Zig could keep.
		if n := testing.AllocsPerRun(100, f); n < 2 {
			t.Errorf("a call with %s allocates %v times, want the memory and the block to be on the heap", name, n)
		}
	}
}

func BenchmarkFloat(b *testing.B) {
	requireZig(b)
	for b.Loop() {
		CDouble(1)
	}
}

func BenchmarkStruct(b *testing.B) {
	requireZig(b)
	b.ReportAllocs()
	for b.Loop() {
		CEchoD2(-7, D2{1, 2}, 1.5)
	}
}
