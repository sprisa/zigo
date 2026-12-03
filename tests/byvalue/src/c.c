// Functions that take and return structs by value, which check all of their
// arguments. z.zig has the same ones in Zig: zigo's adapters are in C, so
// they must agree with both compilers.
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

typedef struct { float x; } F1;
typedef struct { float x; float y; } F2;
typedef struct { float x; float y; float z; } F3;
typedef struct { float x; float y; float z; float w; } F4;
typedef struct { float a[5]; } F5;
typedef struct { double x; } D1;
typedef struct { double x; double y; } D2;
typedef struct { double x; double y; double z; } D3;
typedef struct { double a[4]; } D4;
typedef struct { float x; double y; } FD;
typedef struct { double x; int64_t n; } DI;
typedef struct { int64_t n; double x; } ID;
typedef struct { float x; int32_t n; } FI;
typedef struct { int32_t n; float x; float y; } IFF;
typedef struct { int32_t n; } I1;
typedef struct { int64_t n; int64_t m; } I2;
typedef struct { int64_t n; int64_t m; int64_t k; } I3;
typedef struct { uint8_t a[3]; } Bytes3;
typedef struct { uint8_t a[12]; } Bytes12;
typedef struct { int16_t a[5]; } Shorts5;
typedef struct { int64_t a[9]; } Big;
typedef struct { uint8_t a; double b; uint16_t c; _Bool d; } Mixed;
typedef struct { float a[2][2]; } Matrix;
typedef struct { F2 a; F2 b[1]; } Nested;
typedef struct { Mixed a; I1 b; Bytes3 c[2]; } Deep;

typedef union { double d; int64_t n; float f[2]; } Number;
typedef struct { uint32_t tag; Number value; } Tagged;
typedef union { float one; float two[2]; } Floats;
typedef union { double d; uint8_t bytes[24]; } Large;
typedef struct { const uint8_t *data; uint32_t len; } Data;

// echo returns v if its other arguments are right. late's do not leave any
// registers for v and w, whatever they have in them. It returns the one that
// q chooses. These do not compare structs, since padding can change.
#define FUNCTIONS(T) \
	T c_echo_##T(int32_t a, T v, double b) \
	{ \
		T zero = {0}; \
		return a == -7 && b == 1.5 ? v : zero; \
	} \
	T c_late_##T(int64_t a, int8_t b, int64_t c, int64_t d, int64_t e, int64_t f, int64_t g, int64_t h, \
		double i, float j, double k, double l, double m, double n, double o, double p, \
		T v, int16_t q, T w, float r) \
	{ \
		T zero = {0}; \
		bool ok = a == 1 && b == -2 && c == 3 && d == 4 && e == 5 && f == 6 && g == 7 && h == 8 && \
			i == 1.5 && j == 2.5f && k == 3.5 && l == 4.5 && m == 5.5 && n == 6.5 && o == 7.5 && p == 8.5 && \
			(q == 9 || q == -9) && r == 9.5f; \
		return !ok ? zero : q == 9 ? v : w; \
	}

FUNCTIONS(F1)
FUNCTIONS(F2)
FUNCTIONS(F3)
FUNCTIONS(F4)
FUNCTIONS(F5)
FUNCTIONS(D1)
FUNCTIONS(D2)
FUNCTIONS(D3)
FUNCTIONS(D4)
FUNCTIONS(FD)
FUNCTIONS(DI)
FUNCTIONS(ID)
FUNCTIONS(FI)
FUNCTIONS(IFF)
FUNCTIONS(I1)
FUNCTIONS(I2)
FUNCTIONS(I3)
FUNCTIONS(Bytes3)
FUNCTIONS(Bytes12)
FUNCTIONS(Shorts5)
FUNCTIONS(Big)
FUNCTIONS(Mixed)
FUNCTIONS(Matrix)
FUNCTIONS(Nested)
FUNCTIONS(Deep)
FUNCTIONS(Tagged)
FUNCTIONS(Number)
FUNCTIONS(Floats)
FUNCTIONS(Large)

float c_float(float a) { return a * 2; }
double c_double(double a) { return a * 2; }
float c_mix(float a, double b, int8_t c, float d, bool e, uint16_t f) { return a + b + c + d + (e ? 100 : 0) + f; }
bool c_less(double a, float b) { return a < b; }
void c_store(double *to, double v) { *to = v; }
int64_t c_many(int8_t a, uint8_t b, int16_t c, uint16_t d, int32_t e, uint32_t f, int64_t g, bool h, const int32_t *i, int8_t j)
{
	return a + b * 2 + c * 3 + d * 4 + (int64_t)e * 5 + (int64_t)f * 6 + g * 7 + h * 8 + *i * 9 + j * 10;
}
void c_many_stores(int32_t *a, int32_t *b, int32_t *c, int32_t *d, int32_t *e, int32_t *f, int32_t *g)
{
	*a = 1, *b = 2, *c = 3, *d = 4, *e = 5, *f = 6, *g = 7;
}
// A negative result checks that its sign is extended.
int8_t c_negative(Data d) { return -(int8_t)d.len; }
int64_t c_sum(Data a, Data b)
{
	int64_t sum = 0;
	for (uint32_t i = 0; i < a.len; i++) sum += a.data[i];
	for (uint32_t i = 0; i < b.len; i++) sum += b.data[i];
	return sum;
}
Data c_skip(Data d, uint32_t n) { return (Data){d.data + n, d.len - n}; }

// zigo must skip these: it cannot pass their parameters.
typedef struct { uint32_t a : 3, b : 5; } Bits;
typedef struct { _Alignas(16) uint64_t a; uint64_t b; } Aligned;
typedef struct __attribute__((packed)) { uint8_t a; uint32_t b; } PackedC;
typedef union { void *p; uint64_t n; } Pointer;
typedef float Vector __attribute__((vector_size(16)));
typedef struct { Vector v; } VectorStruct;
typedef __attribute__((aligned(16))) int64_t AlignedInt;
typedef struct { AlignedInt a; int64_t b; } AlignedField;
uint32_t skip_bits(Bits v) { return v.a; }
uint64_t skip_aligned(Aligned v) { return v.a; }
uint32_t skip_packed(PackedC v) { return v.b; }
uint64_t skip_pointer_union(Pointer v) { return v.n; }
float skip_vector(Vector v) { return v[0]; }
float skip_vector_struct(VectorStruct v) { return v.v[0]; }
int64_t skip_aligned_field(AlignedField v) { return v.a; }
long double skip_long_double(long double v) { return v; }
int skip_va_list(__builtin_va_list v) { return __builtin_va_arg(v, int); }
int skip_int128(__int128 v) { return (int)v; }
// Its struct is different on each platform.
#ifdef __aarch64__
typedef struct { int32_t a, b; } Platform;
#else
typedef struct { int64_t a; double b; } Platform;
#endif
double skip_platform(Platform v) { return v.a + v.b; }
