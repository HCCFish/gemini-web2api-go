package app

import (
	"fmt"
	"strings"
	"testing"
)

func TestMergeAccountSetCookiesSkipsStaleAfterSync(t *testing.T) {
	resetSeedState(t)
	base := "SAPISID=e; __Secure-1PSID=f; __Secure-1PSIDTS=t1; SIDCC=s1; OSID=o"
	id, err := accountAdd("sync-race", base, "")
	if err != nil {
		t.Fatalf("插账号失败: %v", err)
	}
	t.Cleanup(func() { _ = accountDelete(id) })

	baseGen := accountCookieGeneration(id)

	newer := "SAPISID=e; __Secure-1PSID=f; __Secure-1PSIDTS=new2; SIDCC=s2; OSID=o"
	if r, err := accountSync("sync-race", 0, newer); err != nil || r.Action != "updated" {
		t.Fatalf("accountSync 应更新成功: %+v %v", r, err)
	}

	_, _, wrote := mergeAccountSetCookies(id, []string{"SIDCC=stale_s1b; path=/"}, base, baseGen, true)
	if wrote {
		t.Fatal("长请求在同步之后返回时不应覆盖数据库")
	}
	got := accountByID(id).Cookie
	if !strings.Contains(got, "__Secure-1PSIDTS=new2") || !strings.Contains(got, "SIDCC=s2") {
		t.Fatalf("数据库被旧请求覆盖: %q", got)
	}
	if strings.Contains(got, "stale_s1b") {
		t.Fatalf("旧响应的 SIDCC 不应写入: %q", got)
	}
}

func TestMergeAccountSetCookiesSkipsStaleWhenPSIDTSChanged(t *testing.T) {
	resetSeedState(t)
	base := "SAPISID=e; __Secure-1PSID=f; __Secure-1PSIDTS=t1; SIDCC=s1; OSID=o"
	id, err := accountAdd("psidts-race", base, "")
	if err != nil {
		t.Fatalf("插账号失败: %v", err)
	}
	t.Cleanup(func() { _ = accountDelete(id) })

	baseGen := accountCookieGeneration(id)

	// 模拟绕过代际计数直接改写 DB 中的 __Secure-1PSIDTS。
	changed := "SAPISID=e; __Secure-1PSID=f; __Secure-1PSIDTS=t2; SIDCC=s2; OSID=o"
	if _, err := getDB().Exec(`UPDATE accounts SET cookie=? WHERE id=?`, changed, id); err != nil {
		t.Fatal(err)
	}

	_, _, wrote := mergeAccountSetCookies(id, []string{"SIDCC=stale_s1b; path=/"}, base, baseGen, true)
	if wrote {
		t.Fatal("__Secure-1PSIDTS 已变化时不应写入旧请求的 Set-Cookie")
	}
	got := accountByID(id).Cookie
	if !strings.Contains(got, "__Secure-1PSIDTS=t2") || !strings.Contains(got, "SIDCC=s2") {
		t.Fatalf("数据库不应被旧请求改动: %q", got)
	}
}

func TestMergeAccountSetCookiesMergesIntoLatestDB(t *testing.T) {
	resetSeedState(t)
	base := "SAPISID=e; __Secure-1PSID=f; __Secure-1PSIDTS=t1; SIDCC=s1; __Secure-1PSIDCC=p1"
	id, err := accountAdd("concurrent-merge", base, "")
	if err != nil {
		t.Fatalf("插账号失败: %v", err)
	}
	t.Cleanup(func() { _ = accountDelete(id) })

	gen := accountCookieGeneration(id)

	_, _, wrote1 := mergeAccountSetCookies(id, []string{"SIDCC=s2; path=/"}, base, gen, true)
	if !wrote1 {
		t.Fatal("第一个请求应成功写入 SIDCC")
	}
	_, updated2, wrote2 := mergeAccountSetCookies(id, []string{"__Secure-1PSIDCC=p2; path=/"}, base, gen, true)
	if !wrote2 {
		t.Fatal("第二个同代际请求应成功合并 __Secure-1PSIDCC")
	}
	got := accountByID(id).Cookie
	if got != updated2 {
		t.Fatalf("返回值与库里不一致: ret=%q db=%q", updated2, got)
	}
	if !strings.Contains(got, "SIDCC=s2") || !strings.Contains(got, "__Secure-1PSIDCC=p2") {
		t.Fatalf("两次不冲突的 Set-Cookie 更新都应保留: %q", got)
	}
}

func TestMergeAccountSetCookiesIdentityGuard(t *testing.T) {
	resetSeedState(t)
	base := "SAPISID=keep; __Secure-1PSID=same; __Secure-1PSIDTS=t1; SIDCC=s1"
	id, err := accountAdd("id-guard", base, "")
	if err != nil {
		t.Fatalf("插账号失败: %v", err)
	}
	t.Cleanup(func() { _ = accountDelete(id) })

	gen := accountCookieGeneration(id)
	for name, sc := range map[string]string{
		"SAPISID":        "SAPISID=other; path=/",
		"__Secure-1PSID": "__Secure-1PSID=other; path=/",
	} {
		_, _, wrote := mergeAccountSetCookies(id, []string{sc}, base, gen, true)
		if wrote {
			t.Errorf("改变 %s 的 Set-Cookie 应被拒绝", name)
		}
		if got := accountByID(id).Cookie; got != base {
			t.Errorf("改变 %s 后数据库不应变化: %q", name, got)
		}
	}
}

func TestRotateAccountMergesIntoLatestDBWithoutClobberingSync(t *testing.T) {
	resetSeedState(t)
	up := &fakeRotateUpstream{sentinelStatus: 200}
	useFakeRotateUpstream(t, up)

	oldSnap := addRotateTestAccount(t, "SAPISID=r1; __Secure-1PSID=p1; __Secure-1PSIDTS=oldts; OSID=old_osid; SIDCC=oldcc")

	synced := "SAPISID=r1; __Secure-1PSID=p1; __Secure-1PSIDTS=oldts; OSID=new_osid; SIDCC=oldcc"
	if r, err := accountSync("rotate-test", 0, synced); err != nil || r.Action != "updated" {
		t.Fatalf("accountSync 更新 OSID 失败: %+v %v", r, err)
	}

	if _, _, err := rotateAccount(oldSnap); err != nil {
		t.Fatalf("rotateAccount 失败: %v", err)
	}
	got := accountByID(oldSnap.ID).Cookie
	if !strings.Contains(got, "OSID=new_osid") {
		t.Fatalf("rotateAccount 不应覆盖同步写入的新 OSID: %q", got)
	}
	if !strings.Contains(got, "__Secure-1PSIDTS=newts") {
		t.Fatalf("rotateAccount 应写入新 __Secure-1PSIDTS: %q", got)
	}
}

func TestAccountSyncDoesNotRollBackSupersededPSIDTS(t *testing.T) {
	resetSeedState(t)
	up := &fakeRotateUpstream{sentinelStatus: 200}
	useFakeRotateUpstream(t, up)

	t1 := "SAPISID=r1; __Secure-1PSID=p1; __Secure-1PSIDTS=t1; OSID=o1; SIDCC=s1"
	r, err := accountSync("rollback-test", 0, t1)
	if err != nil || r.Action != "added" {
		t.Fatalf("首次同步失败: %+v %v", r, err)
	}
	id := r.ID
	t.Cleanup(func() {
		_ = accountDelete(id)
		forgetSessionProof(id)
		psidtsMu.Lock()
		delete(psidtsLastAt, id)
		psidtsMu.Unlock()
		sidccMu.Lock()
		delete(sidccResumeAt, id)
		sidccMu.Unlock()
	})

	a := *accountByID(id)
	if _, _, err := rotateAccount(a); err != nil {
		t.Fatalf("rotateAccount 失败: %v", err)
	}
	if got := accountByID(id).Cookie; !strings.Contains(got, "__Secure-1PSIDTS=newts") {
		t.Fatalf("轮转后应为 newts: %q", got)
	}

	// 账号健康时，浏览器定时同步重推旧 t1 不应回滚 newts。
	if r, err := accountSync("rollback-test", 0, t1); err != nil || r.Action != "unchanged" {
		t.Fatalf("旧 t1 不应覆盖轮转后的 newts: %+v %v", r, err)
	}
	if got := accountByID(id).Cookie; !strings.Contains(got, "__Secure-1PSIDTS=newts") {
		t.Fatalf("库里应仍为 newts: %q", got)
	}

	// 真正新的 t3 必须正常更新。
	t3 := "SAPISID=r1; __Secure-1PSID=p1; __Secure-1PSIDTS=t3; OSID=o1; SIDCC=s3"
	if r, err := accountSync("rollback-test", 0, t3); err != nil || r.Action != "updated" {
		t.Fatalf("新 t3 应正常更新: %+v %v", r, err)
	}
	if got := accountByID(id).Cookie; !strings.Contains(got, "__Secure-1PSIDTS=t3") {
		t.Fatalf("库里应更新为 t3: %q", got)
	}

	// 再轮转一次（把 t3 标成 superseded），然后模拟账号自动停用：此时重推 t3 仍须能恢复账号。
	oldRotate := rotateTransport
	rotateTransport = func(method, url string, _ map[string]string, body []byte, _ string) (int, []string, []byte, error) {
		if method == "POST" && string(body) == rotate1PSIDTSBody {
			return 200, []string{
				"__Secure-1PSIDTS=newts2; Domain=.google.com; Secure; HttpOnly",
			}, []byte(")]}'\n"), nil
		}
		return 0, nil, nil, fmt.Errorf("unexpected %s %s", method, url)
	}
	t.Cleanup(func() { rotateTransport = oldRotate })
	psidtsMu.Lock()
	delete(psidtsLastAt, id)
	psidtsMu.Unlock()

	if _, _, err := rotateAccount(*accountByID(id)); err != nil {
		t.Fatalf("第二次 rotateAccount 失败: %v", err)
	}
	if _, err := getDB().Exec(`UPDATE accounts SET status='disabled', fail_count=?, last_error='no SNlM0e' WHERE id=?`,
		maxCookieAuthFailures, id); err != nil {
		t.Fatal(err)
	}
	if r, err := accountSync("rollback-test", 0, t3); err != nil || r.Action != "updated" {
		t.Fatalf("账号自动停用时重推 t3 必须允许恢复: %+v %v", r, err)
	}
	after := accountByID(id)
	if after.Status != "enabled" || after.FailCount != 0 || !strings.Contains(after.Cookie, "__Secure-1PSIDTS=t3") {
		t.Fatalf("账号应已恢复并使用 t3: %+v", after)
	}
}
