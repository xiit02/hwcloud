package task

import "testing"

func TestClassifyHuaweiLoginBlocker(t *testing.T) {
	// 1. 正常华为云密码登录页（自带「短信验证码登录」切换 Tab）绝不能误杀为 need_sms
	normalPage := huaweiBlockerSnapshot{
		URL:         "https://auth.huaweicloud.com/authui/login/id",
		Text:        "华为账号登录\n密码登录 短信验证码登录 扫码登录\n请输入手机号/邮箱/华为账号\n登录\n忘记密码\n使用短信验证码",
		HasPwdInput: true,
	}
	if got := classifyHuaweiLoginBlocker(normalPage); got != nil {
		t.Fatalf("normal password login page with SMS tab must NOT be flagged as blocker, got: %+v", got)
	}

	// 2. 密码错误应立刻识别为 wrong_password
	wrongPwd := huaweiBlockerSnapshot{
		URL:         "https://auth.huaweicloud.com/authui/login/id",
		Text:        "密码登录 短信验证码登录\n账号或密码错误",
		ErrorText:   "账号或密码错误",
		HasPwdInput: true,
	}
	if got := classifyHuaweiLoginBlocker(wrongPwd); got == nil || got.Stage != "wrong_password" {
		t.Fatalf("expected wrong_password, got: %+v", got)
	}

	// 3. 滑块验证
	slider := huaweiBlockerSnapshot{
		URL:         "https://auth.huaweicloud.com/authui/login/id",
		Text:        "请完成安全验证",
		HasPwdInput: true,
		HasSlider:   true,
	}
	if got := classifyHuaweiLoginBlocker(slider); got == nil || got.Stage != "slider_failed" {
		t.Fatalf("expected slider_failed, got: %+v", got)
	}

	// 4. 密码提交后真正跳转到了短信验证码输入页（密码框消失 + 验证码输入框可见）
	realSmsPage := huaweiBlockerSnapshot{
		URL:            "https://id1.cloud.huawei.com/CAS/portal/userVerify",
		Text:           "身份验证\n已向您的手机 138****0000 发送验证码\n获取验证码",
		HasPwdInput:    false,
		HasSmsInput:    true,
		HasSendCodeBtn: true,
	}
	if got := classifyHuaweiLoginBlocker(realSmsPage); got == nil || got.Stage != "need_sms" {
		t.Fatalf("expected need_sms for post-password SMS page, got: %+v", got)
	}

	// 5. 密码页上真正弹出了二次验证弹窗（dialogText 非空）
	realSmsDialog := huaweiBlockerSnapshot{
		URL:         "https://auth.huaweicloud.com/authui/login/id",
		Text:        "密码登录 短信验证码登录",
		DialogText:  "安全验证\n请输入短信验证码\n获取验证码",
		HasPwdInput: true,
		HasSmsInput: true,
	}
	if got := classifyHuaweiLoginBlocker(realSmsDialog); got == nil || got.Stage != "need_sms" {
		t.Fatalf("expected need_sms for verification dialog, got: %+v", got)
	}

	// 6. 多账号选择页
	multiAcc := huaweiBlockerSnapshot{
		URL:         "https://auth.huaweicloud.com/authui/login/id",
		Text:        "请选择登录账号\ndemo_user_1\ndemo_user_2",
		HasPwdInput: false,
	}
	if got := classifyHuaweiLoginBlocker(multiAcc); got == nil || got.Stage != "need_manual" {
		t.Fatalf("expected need_manual, got: %+v", got)
	}

	// 7. 华为云新版遮罩弹窗：底层密码框仍可见，叠加显示「需要验证您的身份」与短信验证码输入框（即使弹窗外层 class 未被 collectText 命中也应立即检出）
	overlaySms := huaweiBlockerSnapshot{
		URL:            "https://auth.huaweicloud.com/authui/login.html",
		Text:           "手机号登录 密码登录 登录 需要验证您的身份 为了您的账号安全，请进行身份验证。 请输入 176******89 的验证码 获取验证码 选择其他验证方式 取消 验证",
		HasPwdInput:    true,
		HasSmsInput:    true,
		HasSendCodeBtn: true,
	}
	if got := classifyHuaweiLoginBlocker(overlaySms); got == nil || got.Stage != "need_sms" {
		t.Fatalf("expected need_sms for overlay SMS verification modal, got: %+v", got)
	}
}

func TestIsHuaweiLoginURL(t *testing.T) {
	if !isHuaweiLoginURL("https://auth.huaweicloud.com/authui/login.html?service=x") {
		t.Fatal("expected auth.huaweicloud.com to be login URL")
	}
	if !isHuaweiLoginURL("https://id1.cloud.huawei.com/UnifiedIDMPortal/portal/index.html") {
		t.Fatal("expected id1.cloud.huawei.com to be login URL")
	}
	if isHuaweiLoginURL("https://grow.developer.huaweicloud.com/home") {
		t.Fatal("grow.developer.huaweicloud.com should NOT be login URL")
	}
}
