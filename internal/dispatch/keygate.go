// 按幂等键分片的并发闸门：同一把键的派单请求串行执行。
//
// 为什么需要它：幂等这件事有两个层次，容易只做一半。
//
//	键一样 → 上游不重复派单（ITSM 按 Idempotency-Key 去重）
//	键一样 → **本产品也不重复外呼**
//
// 只靠上游去重不够：两个界面同时点了同一台设备，两个 goroutine 都还没
// 派出去就被「查台账 → 占位 → 外呼」这条链跑了一遍 —— 两次外呼、两次
// 工单号（哪怕上游按同一把键只认一张，另一张也是一次白跑的上游压力，
// 还多出一条重投痕迹）。真实场景不是假设：设备科两个人同时处理同一期
// 清单、或者界面重试与定时重投撞在一起，都会撞上。
//
// 所以本闸门把「查台账 → 占位 → 外呼 → 结算」整段按幂等键串起来：
// 第二个 goroutine 拿到闸门时，台账里已经有那条记录了 —— 它直接复用既有
// 工单号，**一次外呼都不发**。
//
// 闸门按键分片，不是全局一把锁：不同设备互不阻塞（设备科一屏几十台设备，
// 全局锁会把派单排成一列）。
package dispatch

import (
	"context"
	"sync"
)

// keyGate 按幂等键分片的并发闸门。
//
// 零值可用（内部按需建表），所以 &Dispatcher{...} 这种直接构造的写法
// 也拿得到并发保证。
type keyGate struct {
	mu    sync.Mutex
	locks map[string]*gateEntry
}

// gateEntry 一把键的闸门。
type gateEntry struct {
	// ch 是一个容量 1 的信号量：塞一个 token 进去 = 闸门开着。
	ch chan struct{}
	// refs 持有者 + 等待者计数。为 0 时这条记录可以从表里删掉。
	refs int
}

// acquire 拿到某把键的闸门，返回释放函数。
//
// ctx 取消时返回 ctx.Err()，**不**占着闸门 —— 否则一个被取消的请求会把
// 这把键堵住，后面所有重投都跟着卡住。
func (g *keyGate) acquire(ctx context.Context, key string) (func(), error) {
	g.mu.Lock()
	if g.locks == nil {
		g.locks = make(map[string]*gateEntry)
	}
	e := g.locks[key]
	if e == nil {
		e = &gateEntry{ch: make(chan struct{}, 1)}
		e.ch <- struct{}{} // 闸门初始为开
		g.locks[key] = e
	}
	e.refs++
	g.mu.Unlock()

	select {
	case <-e.ch:
		return func() { g.release(key, e) }, nil
	case <-ctx.Done():
		g.dropRef(key, e)
		return nil, ctx.Err()
	}
}

// release 归还闸门。
//
// 顺序要紧：先把 token 塞回信号量（让等着的人能进去），再减引用计数。
// 反过来的话，等待者醒来时表里那条记录可能已经被删了 —— 于是同一个键
// 会同时存在两条记录，两把闸门，互斥失效。
func (g *keyGate) release(key string, e *gateEntry) {
	e.ch <- struct{}{}
	g.mu.Lock()
	e.refs--
	if e.refs <= 0 {
		delete(g.locks, key)
	}
	g.mu.Unlock()
}

// dropRef 放弃一次等待（ctx 取消）：只减引用计数，不动信号量。
func (g *keyGate) dropRef(key string, e *gateEntry) {
	g.mu.Lock()
	e.refs--
	if e.refs <= 0 {
		delete(g.locks, key)
	}
	g.mu.Unlock()
}
