#!/usr/bin/env python3
"""生成独立留出测试集（held-out）：作者内核之外的并发模式，用于探测 FP/FN。

用法: python3 gen_heldout.py [输出目录]   （默认 ./heldout）
每个用例是独立 go module，含 expect.json: {"races":N,"note":"..."}。
标注口径：races>0 = 程序存在真实数据竞争（以 Go 内存模型判定，并用 go run/test -race 复核）。
"""
import json, os, sys

GOMOD = "module heldout\n\ngo 1.23\n"
S = 'import "sync"\n'

CASES = {}

# ---------- TP：嵌套 spawn 写全局（内核 26/27 的混淆点单列） ----------
CASES["h01-nested-spawn-global"] = (1, """
package main

import "sync"

var sink int

func main() {
	var wg, inner sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			inner.Add(1)
			go func() {
				defer inner.Done()
				sink = i // 4 个内层协程无保护写全局
			}()
		}(i)
	}
	wg.Wait()
	inner.Wait()
	_ = sink
}
""", "循环内外层协程各自再 spawn 内层协程写全局 sink；无任何同步")

CASES["h02-nested-spawn-single"] = (1, """
package main

import "sync"

var g int

func main() {
	var outer, inner sync.WaitGroup
	outer.Add(1)
	inner.Add(2)
	go func() {
		defer outer.Done()
		go func() { defer inner.Done(); g = 1 }()
		go func() { defer inner.Done(); g = 2 }()
	}()
	outer.Wait()
	inner.Wait()
	_ = g
}
""", "单个外层协程内 spawn 两个内层协程写全局 g（非循环）")

# ---------- TP：跨函数访问（方法接收者 / 接口 / map 中的指针 / 全局指针） ----------
CASES["h03-method-receiver-write"] = (1, """
package main

import "sync"

type C struct{ n int }

func (c *C) Inc() { c.n++ }

var c C

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Inc()
		}()
	}
	wg.Wait()
	_ = c.n
}
""", "写发生在方法体内（通过接收者），4 个 goroutine 调用 c.Inc()")

CASES["h04-interface-method-write"] = (1, """
package main

import "sync"

type C struct{ n int }

func (c *C) Inc() { c.n++ }

type I interface{ Inc() }

func main() {
	var wg sync.WaitGroup
	c := &C{}
	var i I = c
	for k := 0; k < 4; k++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			i.Inc()
		}()
	}
	wg.Wait()
	_ = c.n
}
""", "接口调度：goroutine 调用接口方法，方法内通过指针接收者写字段")

CASES["h05-map-of-pointers-write"] = (1, """
package main

import "sync"

type T struct{ n int }

var m = map[string]*T{"a": {}}

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m["a"].n++
		}()
	}
	wg.Wait()
	_ = m["a"].n
}
""", "根经全局 map 索引得到指针再写字段 m[\"a\"].n++")

CASES["h06-global-pointer-field"] = (1, """
package main

import "sync"

type cell struct{ v int }

var c = &cell{}

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.v++
		}()
	}
	wg.Wait()
	_ = c.v
}
""", "全局指针 c 指向堆对象，多协程写 c.v")

CASES["h07-go-method-value"] = (1, """
package main

import "sync"

type W struct{ n int }

func (w *W) Run() { w.n++ }

func main() {
	var wg sync.WaitGroup
	w := &W{}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.Run()
		}()
	}
	wg.Wait()
	_ = w.n
}
""", "spawn 站点调用对象方法 w.Run()，写在方法体内")

CASES["h08-global-slice-elem"] = (1, """
package main

import "sync"

type T struct{ f int }

var items = make([]T, 4)

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items[0].f++
		}()
	}
	wg.Wait()
	_ = items[0].f
}
""", "全局切片同一元素字段 items[0].f++")

CASES["h09-defer-writes-global"] = (1, """
package main

import "sync"

var g int

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { g++ }()
		}()
	}
	wg.Wait()
	_ = g
}
""", "写在 goroutine 的 defer 闭包中")

# ---------- TP：常见竞态形态 ----------
CASES["h10-closure-captured-local"] = (1, """
package main

import "sync"

func main() {
	var x int
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x++
		}()
	}
	wg.Wait()
	_ = x
}
""", "经典：两个 goroutine 闭包捕获主协程局部变量 x 并自增")

CASES["h11-ptr-arg-to-goroutine"] = (1, """
package main

import "sync"

func worker(p *int, wg *sync.WaitGroup) {
	defer wg.Done()
	*p++
}

func main() {
	var x int
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go worker(&x, &wg)
	}
	wg.Wait()
	_ = x
}
""", "局部变量取地址作为 goroutine 函数参数，被调方 *p++")

CASES["h12-atomic-mixed"] = (1, """
package main

import (
	"sync"
	"sync/atomic"
)

var n int64

func main() {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); atomic.AddInt64(&n, 1) }()
	go func() { defer wg.Done(); n++ }() // 普通写与原子写混用：竞态
	wg.Wait()
}

""", "一方 atomic.AddInt64，另一方普通 n++（原子/普通混用）")

CASES["h13-slice-append-global"] = (1, """
package main

import "sync"

var data []int

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			data = append(data, i)
		}(i)
	}
	wg.Wait()
	_ = data
}
""", "多协程 append 到全局切片（写切片头）")

CASES["h14-chan-close-then-write"] = (1, """
package main

import "sync"

var x int

func main() {
	ch := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		x = 1
		close(ch)
	}()
	go func() {
		defer wg.Done()
		<-ch
		x = 2 // B 写
	}()
	go func() {
		defer wg.Done()
		<-ch
		_ = x // C 读：与 B 无 HB
	}()
	wg.Wait()
}
""", "close→recv 两个接收方，其中一方写 x 另一方读 x：接收方之间无 HB")

CASES["h15-chan-send-then-write"] = (1, """
package main

import "sync"

var x int

func main() {
	ch := make(chan struct{}, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		ch <- struct{}{}
		x = 1 // 写在 send 之后，不被 send→recv 边覆盖
	}()
	go func() {
		defer wg.Done()
		<-ch
		_ = x
	}()
	wg.Wait()
}
""", "写在 send 之后、读在 recv 之后：send→recv 边不能覆盖该写")

CASES["h16-chan-recv-some-unsync"] = (1, """
package main

import "sync"

var x int

func main() {
	ch := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		x = 1
		ch <- struct{}{}
	}()
	go func() {
		defer wg.Done()
		<-ch
		_ = x // 受 HB 保护
	}()
	go func() {
		defer wg.Done()
		_ = x // 不受保护：与写竞争
	}()
	wg.Wait()
}
""", "一个读者经 channel 受保护，另一个读者裸读")

CASES["h17-activation-two-children"] = (1, """
package main

import "sync"

func job() {
	var n int
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		n++
	}()
	go func() {
		defer wg.Done()
		_ = n
	}()
	wg.Wait()
}

func main() {
	for i := 0; i < 2; i++ {
		job()
	}
}
""", "同一次激活内 spawn 的两个子协程一写一读局部 n；函数被调用两次（跨激活不应吞掉同激活内竞态）")

CASES["h18-context-cancel-inflight"] = (1, """
package main

import (
	"context"
	"time"
)

func main() {
	var x int
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			default:
				x++
			}
		}
	}()
	time.Sleep(5 * time.Millisecond)
	cancel()
	for i := 0; i < 100; i++ {
		_ = x // 与仍在运行的写竞争（cancel 不建立 HB）
	}
	<-done
}
""", "context 取消不与在途写建立 HB；cancel 后立即读 x 是竞态")

CASES["h19-after-func"] = (1, """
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
""", "time.AfterFunc 回调写全局 g，主协程稍后也写 g")

CASES["h20-tparallel"] = (1, """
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
""", "t.Parallel() 子测试并行写包级变量 counter（test 包）")

# ---------- TN：应不报（精度探针） ----------
CASES["h21-atomic-clean"] = (0, """
package main

import (
	"sync"
	"sync/atomic"
)

var n int64

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			atomic.AddInt64(&n, 1)
		}()
	}
	wg.Wait()
	_ = atomic.LoadInt64(&n)
}
""", "全部原子访问")

CASES["h22-defer-unlock"] = (0, """
package main

import "sync"

var x int
var mu sync.Mutex

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu.Lock()
			defer mu.Unlock()
			x++
		}()
	}
	wg.Wait()
	_ = x
}
""", "Lock + defer Unlock 保护的写")

CASES["h23-rwmutex-defer"] = (0, """
package main

import "sync"

var x int
var mu sync.RWMutex

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu.RLock()
			defer mu.RUnlock()
			_ = x
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		mu.Lock()
		defer mu.Unlock()
		x++
	}()
	wg.Wait()
}
""", "RWMutex：读者 RLock/defer RUnlock，写者 Lock/defer Unlock")

CASES["h24-select-recv"] = (0, """
package main

import "sync"

var x int

func main() {
	ch1 := make(chan struct{})
	ch2 := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		x = 1
		ch1 <- struct{}{}
	}()
	go func() {
		defer wg.Done()
		select {
		case <-ch1:
		case <-ch2:
		}
		_ = x
	}()
	wg.Wait()
}
""", "读者经 select 的 <-ch1 分支接收；写者在 send 前写 x（send→recv HB 覆盖）")

CASES["h25-cond-clean"] = (0, r"""
package main

import "sync"

var (
	mu    sync.Mutex
	cond  = sync.NewCond(&mu)
	count int
)

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu.Lock()
			count++
			cond.Signal()
			mu.Unlock()
		}()
	}
	wg.Wait()
	mu.Lock()
	_ = count
	mu.Unlock()
}
""", "sync.Cond 配合 Mutex：写均在临界区内")

CASES["h26-distinct-slice-index"] = (0, """
package main

import "sync"

var data = make([]int, 8)

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			data[i] = i
		}(i)
	}
	wg.Wait()
}
""", "8 个 goroutine 写切片的不同下标 data[i]：不同内存位置，不是竞态")

CASES["h27-distinct-struct-array-index"] = (0, """
package main

import "sync"

type T struct{ f int }

var arr [8]T

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			arr[i].f = i
		}(i)
	}
	wg.Wait()
}
""", "写数组不同下标的字段 arr[i].f：不同内存位置")

CASES["h28-ptr-over-channel-clean"] = (0, """
package main

import "sync"

type T struct{ a, b int }

func main() {
	ch := make(chan *T)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		t := &T{a: 1}
		t.b = 2
		ch <- t
	}()
	go func() {
		defer wg.Done()
		t := <-ch
		_ = t.a + t.b
	}()
	wg.Wait()
}
""", "对象经 channel 传递：生产者在 send 前写，消费者 recv 后读")

CASES["h29-ptr-over-channel-race"] = (1, """
package main

import "sync"

type T struct{ a int }

func main() {
	ch := make(chan *T)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		t := &T{}
		ch <- t
		t.a = 1 // 写在 send 之后
	}()
	go func() {
		defer wg.Done()
		t := <-ch
		t.a = 2
	}()
	wg.Wait()
}
""", "对象经 channel 传递后双方都写 t.a：send 之后的写不被 HB 覆盖")

CASES["h30-wait-then-read"] = (0, """
package main

import "sync"

func main() {
	var x int
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		x++
	}()
	wg.Wait()
	_ = x
}
""", "单写者 wg.Done，主协程 Wait 后读（Done→Wait HB）")

CASES["h31-once-clean"] = (0, r"""
package main

import "sync"

var (
	g    int
	once sync.Once
)

func main() {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		once.Do(func() { g = 1 })
	}()
	go func() {
		defer wg.Done()
		once.Do(func() {})
		_ = g
	}()
	wg.Wait()
}
""", "sync.Once：一方在 Do 体内写 g，另一方 Do 后读 g")

CASES["h32-range-var-go123"] = (0, """
package main

import "sync"

func main() {
	items := []int{1, 2, 3, 4}
	results := make([]int, len(items))
	var wg sync.WaitGroup
	for i, v := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = v * 2
		}()
	}
	wg.Wait()
	_ = results
}
""", "Go 1.22+ 每次迭代独立的 range 变量，子协程写 results[i] 不同下标")

CASES["h33-writer-readers-mutex-in-helper"] = (0, """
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
""", "锁在辅助方法内：inc/get 各自持 s.mu 访问 map")

# ---------- 内核 26/27 去混淆变体（TN）：去掉全局 sink 这个真竞态 ----------
CASES["h34-closure-call-order-fixed"] = (0, """
package main

import (
	"sync"
	"sync/atomic"
)

type task struct{ n int }

var sink int64

func main() {
	var wg, inner sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			t := task{}
			set := func() { t.n = i }
			set()
			inner.Add(1)
			go func() {
				defer inner.Done()
				atomic.AddInt64(&sink, int64(t.n)) // 读 t.n；sink 用原子写避免混淆
			}()
		}(i)
	}
	wg.Wait()
	inner.Wait()
	_ = atomic.LoadInt64(&sink)
}
""", "内核 26 变体：sink 改为原子操作，仅保留“闭包直调写 t.n → spawn 后读 t.n”")

CASES["h35-loop-local-fresh-fixed"] = (0, """
package main

import (
	"sync"
	"sync/atomic"
)

type task struct{ n int }

var sink int32

func handle(i int, wg *sync.WaitGroup, inner *sync.WaitGroup) {
	defer wg.Done()
	t := task{}
	t.n = i
	inner.Add(1)
	go func() {
		defer inner.Done()
		atomic.AddInt32(&sink, int32(t.n)) // 读 t.n；sink 原子写
	}()
}

func main() {
	var wg, inner sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go handle(i, &wg, &inner)
	}
	wg.Wait()
	inner.Wait()
	_ = sink
}
""", "内核 27 变体：sink 改为原子操作，仅保留“循环内 spawn 被调函数局部 t”")


def main():
	out = sys.argv[1] if len(sys.argv) > 1 else "heldout"
	for name, (races, src, note) in CASES.items():
		d = os.path.join(out, name)
		os.makedirs(d, exist_ok=True)
		if name == "h20-tparallel":
			with open(os.path.join(d, "hp_test.go"), "w") as f:
				f.write(src.lstrip())
            # 需要一个非测试文件使包可加载
			with open(os.path.join(d, "hp.go"), "w") as f:
				f.write("package hp\n")
		else:
			with open(os.path.join(d, "main.go"), "w") as f:
				f.write(src.lstrip())
		with open(os.path.join(d, "go.mod"), "w") as f:
			f.write(GOMOD)
		with open(os.path.join(d, "expect.json"), "w") as f:
			json.dump({"races": races, "known_fp": False, "known_fn": False, "note": note}, f, ensure_ascii=False, indent=2)
	tp = sum(1 for v in CASES.values() if v[0] > 0)
	print(f"wrote {len(CASES)} cases to {out}: TP-expected={tp}, TN-expected={len(CASES)-tp}")


if __name__ == "__main__":
    main()
