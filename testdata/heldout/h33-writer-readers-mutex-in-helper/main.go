package main

import "sync"

type S struct {
	mu sync.Mutex
	m  map[string]int
}

var s = &S{m: map[string]int{}}

func (s *S) inc(k string) {
	s.mu.Lock()
	s.m[k]++
	s.mu.Unlock()
}

func (s *S) get(k string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[k]
}

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.inc("k")
			_ = s.get("k")
		}()
	}
	wg.Wait()
}
