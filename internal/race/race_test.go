package race

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestFirst(t *testing.T) {
	// 0 fails, so 1 starts at once; 1 hangs, so 2 starts after the
	// stagger and wins; 3 never starts, and 1, canceled, is dropped.
	dropped := make(chan int, 1)
	start := time.Now()
	v, err := First(context.Background(), 4, 50*time.Millisecond, func(ctx context.Context, i int) (int, error) {
		switch i {
		case 0:
			return 0, errors.New("fail")
		case 1:
			<-ctx.Done()
		case 3:
			t.Error("3 started")
		}
		return i, nil
	}, func(i int) { dropped <- i })
	if d := time.Since(start); v != 2 || err != nil || d < 50*time.Millisecond || d > time.Second {
		t.Fatal(v, err, d)
	}
	if i := <-dropped; i != 1 {
		t.Fatal(i)
	}
}
