package lnfs

import "testing"

//remoting未配置（masterHost为空串）时不得向空host构造请求：
//空host上报无意义，且在无HTTP组件环境（测试二进制）会触发GetRegularClient panic
func TestRemotingHostsFilterEmpty(t *testing.T) {
	//未配置：newRemoting后masterHost为空，两处均须返回空列表
	r := newRemoting()
	if hosts := r.getRHosts(); len(hosts) != 0 {
		t.Fatalf("未配置时getRHosts应返回空列表,实际%v", hosts)
	}
	if hosts := r.getQHosts(); len(hosts) != 0 {
		t.Fatalf("未配置时getQHosts应返回空列表,实际%v", hosts)
	}

	//正常配置不受影响（slave：以masterHost为准）
	r.Update([]string{"10.0.0.1:8080"}, "10.0.0.2:8080", "10.0.0.3:8080", false, "/nfs")
	if hosts := r.getRHosts(); len(hosts) != 1 || hosts[0] != "10.0.0.2:8080" {
		t.Fatalf("slave的getRHosts应仅含masterHost,实际%v", hosts)
	}
	if hosts := r.getQHosts(); len(hosts) != 1 || hosts[0] != "10.0.0.2:8080" {
		t.Fatalf("slave的getQHosts应仅含masterHost,实际%v", hosts)
	}

	//master：集群hosts+本机地址，空串条目被过滤
	r.Update([]string{"10.0.0.1:8080", ""}, "10.0.0.2:8080", "10.0.0.3:8080", true, "/nfs")
	hosts := r.getRHosts()
	if len(hosts) != 2 || hosts[0] != "10.0.0.1:8080" || hosts[1] != "10.0.0.3:8080" {
		t.Fatalf("master的getRHosts应含集群主机与本机地址且过滤空串,实际%v", hosts)
	}
	if hosts := r.getQHosts(); len(hosts) != 1 || hosts[0] != "10.0.0.1:8080" {
		t.Fatalf("master的getQHosts应仅含集群主机且过滤空串,实际%v", hosts)
	}
}
