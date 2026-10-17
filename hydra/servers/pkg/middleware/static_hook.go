package middleware

//staticMissHook 静态未命中钩子（由NFS本地模式注册：归档文件透明恢复）
var staticMissHook func(rpath string) bool

//SetStaticMissHook 注册静态未命中钩子（返回true表示已尝试恢复、值得重读）
func SetStaticMissHook(f func(rpath string) bool) { staticMissHook = f }
