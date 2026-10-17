package middleware

import "sync/atomic"

//staticMissHook 静态未命中钩子（由NFS本地模式注册：归档文件透明恢复）
//atomic.Value存取：热更窗口DoSetup写钩子与旧引擎请求协程并发读，裸包级变量构成数据竞争
var staticMissHook atomic.Value

//SetStaticMissHook 注册静态未命中钩子（返回true表示已尝试恢复、值得重读；传nil清除）
//atomic.Value直接Store(nil)会panic，清除须存类型化nil
func SetStaticMissHook(f func(rpath string) bool) {
	staticMissHook.Store((func(rpath string) bool)(f))
}

//getStaticMissHook 读取当前钩子快照（未注册/已清除时返回nil）
func getStaticMissHook() func(rpath string) bool {
	v := staticMissHook.Load()
	if v == nil {
		return nil
	}
	if f, ok := v.(func(rpath string) bool); ok {
		return f
	}
	return nil
}
