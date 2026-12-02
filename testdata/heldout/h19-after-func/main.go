package main

import (
	"time"
)

var g int

func main() {
	time.AfterFunc(time.Millisecond, func() { g++ })
	time.Sleep(5 * time.Millisecond)
	g++ // 与 AfterFunc 回调写竞争
	time.Sleep(10 * time.Millisecond)
	_ = g
}
