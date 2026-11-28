package main

func main() {
	m := make(map[int]int)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			m[i] = i
		}
		done <- struct{}{}
	}()
	go func() {
		for i := 100; i < 200; i++ {
			m[i] = i
		}
		done <- struct{}{}
	}()
	<-done
	<-done
}

