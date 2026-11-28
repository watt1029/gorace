#!/usr/bin/env python3
"""生成 M1 内核测试集：每个内核一个独立 Go 模块 + expect.json 标注。
known_fp / known_fn 标注 M1 已知、M2 目标消除的误报/漏报，用于诚实基线。"""
import json, os, pathlib

ROOT = pathlib.Path(__file__).resolve().parent.parent / "testdata" / "kernels"

K = {}

K["01-global-counter"] = (1, False, False, "无保护全局计数", '''
package main

var counter int

func main() {
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			counter++
		}
		done <- struct{}{}
	}()
	go func() {
		for i := 0; i < 1000; i++ {
			counter++
		}
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

K["02-err-capture"] = (1, False, False, "惯用 err 变量闭包捕获", '''
package main

import "fmt"

func main() {
	var err error
	done := make(chan struct{})
	go func() {
		err = fmt.Errorf("a")
		done <- struct{}{}
	}()
	go func() {
		err = fmt.Errorf("b")
		done <- struct{}{}
	}()
	<-done
	<-done
	_ = err
}
''')

K["03-param-struct-field"] = (1, False, False, "指针参数结构体字段", '''
package main

type S struct{ n int }

func inc(s *S) { s.n++ }

func main() {
	s := &S{}
	done := make(chan struct{})
	go func() { inc(s); done <- struct{}{} }()
	go func() { inc(s); done <- struct{}{} }()
	<-done
	<-done
}
''')

K["04-rlock-write"] = (1, False, False, "RLock 临界区内写", '''
package main

import "sync"

var mu sync.RWMutex
var n int

func main() {
	done := make(chan struct{})
	go func() {
		mu.RLock()
		n++
		mu.RUnlock()
		done <- struct{}{}
	}()
	go func() {
		mu.RLock()
		n++
		mu.RUnlock()
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

K["05-partial-lock"] = (1, False, False, "一方持锁一方裸访问", '''
package main

import "sync"

var mu sync.Mutex
var n int

func main() {
	done := make(chan struct{})
	go func() {
		mu.Lock()
		n++
		mu.Unlock()
		done <- struct{}{}
	}()
	go func() {
		n++
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

K["06-different-locks"] = (1, False, False, "两把不同锁无共同保护", '''
package main

import "sync"

var mu1, mu2 sync.Mutex
var n int

func main() {
	done := make(chan struct{})
	go func() {
		mu1.Lock()
		n++
		mu1.Unlock()
		done <- struct{}{}
	}()
	go func() {
		mu2.Lock()
		n++
		mu2.Unlock()
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

K["07-map-concurrent"] = (1, False, False, "并发写非线程安全 map", '''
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
''')

K["08-mutex-protected"] = (0, False, False, "同一 Mutex 保护", '''
package main

import "sync"

var mu sync.Mutex
var n int

func main() {
	done := make(chan struct{})
	go func() {
		mu.Lock()
		n++
		mu.Unlock()
		done <- struct{}{}
	}()
	go func() {
		mu.Lock()
		n++
		mu.Unlock()
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

K["09-rwlock-readread"] = (0, False, False, "读-读共享锁合法", '''
package main

import "sync"

var mu sync.RWMutex
var n int

func main() {
	done := make(chan struct{})
	go func() {
		mu.RLock()
		_ = n
		mu.RUnlock()
		done <- struct{}{}
	}()
	go func() {
		mu.RLock()
		_ = n
		mu.RUnlock()
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

K["10-thread-local"] = (0, False, False, "线程本地变量不共享", '''
package main

func main() {
	done := make(chan struct{})
	go func() {
		sum := 0
		for i := 0; i < 1000; i++ {
			sum++
		}
		_ = sum
		done <- struct{}{}
	}()
	go func() {
		sum := 0
		for i := 0; i < 1000; i++ {
			sum++
		}
		_ = sum
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

K["11-value-copy"] = (0, False, False, "值传递副本不共享", '''
package main

type S struct{ n int }

func work(s S) {
	s.n++
	_ = s
}

func main() {
	s := S{}
	done := make(chan struct{})
	go func() { work(s); done <- struct{}{} }()
	go func() { work(s); done <- struct{}{} }()
	<-done
	<-done
}
''')

K["12-lock-helper"] = (0, False, False, "锁与访问同在辅助函数内", '''
package main

import "sync"

var mu sync.Mutex
var n int

func crit() {
	mu.Lock()
	n++
	mu.Unlock()
}

func main() {
	done := make(chan struct{})
	go func() { crit(); done <- struct{}{} }()
	go func() { crit(); done <- struct{}{} }()
	<-done
	<-done
}
''')

K["13-caller-lock-callee-access"] = (0, False, False, "调用方持锁被调方访问(ctxMust)", '''
package main

import "sync"

var mu sync.Mutex
var n int

func write() { n++ }

func main() {
	done := make(chan struct{})
	go func() {
		mu.Lock()
		write()
		mu.Unlock()
		done <- struct{}{}
	}()
	go func() {
		mu.Lock()
		write()
		mu.Unlock()
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

K["14-wg-sync"] = (0, False, False, "WaitGroup 建立 HB（M2 已建模）", '''
package main

import "sync"

var wg sync.WaitGroup
var data int

func main() {
	wg.Add(1)
	go func() {
		data = 42
		wg.Done()
	}()
	wg.Wait()
	println(data)
}
''')

K["15-chan-sync"] = (0, False, False, "channel 建立 HB（M2 已建模）", '''
package main

var data int

func main() {
	ch := make(chan struct{})
	go func() {
		data = 42
		ch <- struct{}{}
	}()
	<-ch
	println(data)
}
''')

K["16-loop-intra-site"] = (1, False, False, "同站点循环实例间竞争（M2 循环展开 k=2 已覆盖）", '''
package main

import "sync"

func main() {
	s := make([]int, 10)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			s[0]++
			wg.Done()
		}()
	}
	wg.Wait()
}
''')

K["17-ignore-comment"] = (0, False, False, "gorace:ignore 抑制生效", '''
package main

var counter int

func main() {
	done := make(chan struct{})
	go func() {
		counter++ // gorace:ignore 业务确认单写者
		done <- struct{}{}
	}()
	go func() {
		counter++ // gorace:ignore 业务确认单写者
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

K["18-different-fields"] = (0, False, False, "字段敏感:不同字段不竞争", '''
package main

type S struct{ a, b int }

func main() {
	s := &S{}
	done := make(chan struct{})
	go func() { s.a++; done <- struct{}{} }()
	go func() { s.b++; done <- struct{}{} }()
	<-done
	<-done
}
''')

# --- M2 新增：库中介 spawn（errgroup）内核，依赖 golang.org/x/sync ---
# go.sum 需在各内核目录执行一次 `go mod tidy` 生成（已随仓库提交）。
EG = {}

EG["19-errgroup-race"] = (1, "库中介 spawn：errgroup.Go 启动的多个 goroutine 无保护自增（DC-1）", '''
package main

import "golang.org/x/sync/errgroup"

var counter int

func main() {
	var g errgroup.Group
	for i := 0; i < 2; i++ {
		g.Go(func() error {
			counter++
			return nil
		})
	}
	_ = g.Wait()
}
''')

EG["20-errgroup-protected"] = (0, "errgroup 场景下互斥锁仍有效（DC-1 不引入误报）", '''
package main

import (
	"sync"

	"golang.org/x/sync/errgroup"
)

var (
	mu      sync.Mutex
	counter int
)

func main() {
	var g errgroup.Group
	for i := 0; i < 2; i++ {
		g.Go(func() error {
			mu.Lock()
			counter++
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait()
}
''')

EG["21-errgroup-wait"] = (0, "errgroup.Wait 建立隐式完成 HB（DC-1 的必要配对）", '''
package main

import "golang.org/x/sync/errgroup"

var data int

func main() {
	var g errgroup.Group
	g.Go(func() error {
		data = 42
		return nil
	})
	_ = g.Wait()
	println(data)
}
''')


for name, (races, kfp, kfn, note, code) in K.items():
    d = ROOT / name
    d.mkdir(parents=True, exist_ok=True)
    (d / "go.mod").write_text(f"module kernel\n\ngo 1.23\n")
    (d / "main.go").write_text(code.lstrip() + "\n")
    (d / "expect.json").write_text(json.dumps(
        {"races": races, "known_fp": kfp, "known_fn": kfn, "note": note},
        ensure_ascii=False, indent=2) + "\n")
for name, (races, note, code) in EG.items():
    d = ROOT / name
    d.mkdir(parents=True, exist_ok=True)
    (d / "go.mod").write_text(
        "module kernel\n\ngo 1.23\n\nrequire golang.org/x/sync v0.10.0\n")
    (d / "main.go").write_text(code.lstrip() + "\n")
    (d / "expect.json").write_text(json.dumps(
        {"races": races, "known_fp": False, "known_fn": False, "note": note},
        ensure_ascii=False, indent=2) + "\n")

# --- M3 新增：init-only 全局只读 / 运行期全局写 / 字段投影 / 指针单元不重叠 ---
M3 = {}

M3["22-init-global-readonly"] = (0, "包级 map 仅初始化后只读，子 goroutine 读不构成竞态（init-only 抑制）", '''
package main

var cfg = map[string]int{"a": 1, "b": 2}

func main() {
	done := make(chan struct{})
	go func() {
		_ = cfg["a"]
		done <- struct{}{}
	}()
	<-done
}
''')

M3["23-global-runtime-write"] = (1, "全局变量在运行期被一个 goroutine 写、另一个读，无同步（非 init-only，应报）", '''
package main

var counter int

func main() {
	done := make(chan struct{})
	go func() {
		counter = 1
		done <- struct{}{}
	}()
	go func() {
		_ = counter
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

M3["24-field-projection"] = (1, "值结构体整体写 vs 字段读跨 goroutine（M3 字段投影匹配）", '''
package main

type S struct{ A int }

var s S

func main() {
	done := make(chan struct{})
	go func() {
		s = S{A: 1}
		done <- struct{}{}
	}()
	go func() {
		_ = s.A
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

M3["25-pointer-cell-nooverlap"] = (0, "读指针单元 vs 写被指物字段是不同内存，不应误配（kubernetes#6632 类）", '''
package main

type T struct{ X int }

func main() {
	t := &T{}
	done := make(chan struct{})
	go func() {
		_ = t
		done <- struct{}{}
	}()
	go func() {
		t.X = 1
		done <- struct{}{}
	}()
	<-done
	<-done
}
''')

for name, (races, note, code) in M3.items():
    d = ROOT / name
    d.mkdir(parents=True, exist_ok=True)
    (d / "go.mod").write_text("module kernel\n\ngo 1.23\n")
    (d / "main.go").write_text(code.lstrip() + "\n")
    (d / "expect.json").write_text(json.dumps(
        {"races": races, "known_fp": False, "known_fn": False, "note": note},
        ensure_ascii=False, indent=2) + "\n")

print(f"generated {len(K) + len(EG) + len(M3)} kernels at {ROOT}")