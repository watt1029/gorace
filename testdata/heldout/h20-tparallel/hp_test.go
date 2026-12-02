package hp

import (
	"testing"
)

var counter int

func TestParallel(t *testing.T) {
	for i := 0; i < 4; i++ {
		t.Run("sub", func(t *testing.T) {
			t.Parallel()
			counter++
		})
	}
}
