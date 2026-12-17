package guest

import "testing"

func TestAdmission(t *testing.T) {
	maximum := Budget{CPU: 1500, Memory: 384 << 20, Tasks: 128}
	one := Budget{CPU: 750, Memory: 192 << 20, Tasks: 64}
	for _, bad := range []Budget{
		{}, {0, 4096, 1}, {10, 0, 1}, {10, 4096, 0}, {10, 4097, 1},
		{751, 4096, 1}, {10, (192 << 20) + 4096, 1}, {10, 4096, 65},
		{^uint64(0), 4096, 1}, {10, ^uint64(0) - 4095, 1}, {10, 4096, ^uint64(0)},
	} {
		if _, err := one.reserve(bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	left, err := maximum.reserve(one)
	if err != nil || left != one {
		t.Fatalf("first reservation: %+v, %v", left, err)
	}
	empty, err := left.reserve(one)
	if err != nil || empty != (Budget{}) {
		t.Fatalf("exact fit: %+v, %v", empty, err)
	}
	if _, err := empty.reserve(one); err == nil {
		t.Fatal("overcommitted")
	}
	if empty.release(one).release(one) != maximum {
		t.Fatal("budget lost")
	}
}
