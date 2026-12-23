"""Optional integration test. Requires Python Playwright, Chromium and Go."""
import calendar
import os
import shutil
import socket
import subprocess
import tempfile
import time
from pathlib import Path
from playwright.sync_api import sync_playwright, expect


TABS = ["overview", "proactive", "config", "memory", "activity", "tasks", "usage", "ops", "native"]


def check_usage_controls(page):
    for left, right in [("#u-unit", "#u-shape"), ("#u-year", "#u-intensity")]:
        a, b = [page.locator(selector).bounding_box() for selector in (left, right)]
        assert abs(a["y"] - b["y"]) < 1 and a["x"] + a["width"] < b["x"], (a, b)
    boxes = page.locator("#u-legend input")
    expect(boxes).to_have_count(4)
    colors = set()
    for box in boxes.all():
        color = box.evaluate("el => getComputedStyle(el).color")
        colors.add(color)
        expect(box).to_have_css("background-color", color)
        expect(box).to_have_css("border-top-color", color)
        assert box.evaluate("el => getComputedStyle(el, '::before').content") == "none"
    assert len(colors) == 4
    output = page.locator("#u-outputTokens")
    output.uncheck()
    expect(output).to_have_css("background-color", "rgba(0, 0, 0, 0)")
    expect(page.locator('#u-trend rect[fill="#229865"]')).to_have_count(0)
    output.check()
    expect(page.locator('#u-trend rect[fill="#229865"]').first).to_be_attached()


def exercise_usage(page):
    loc = page.locator
    expect(loc("#u-summary")).to_contain_text("40")
    check_usage_controls(page)
    expect(loc("#u-heat button")).to_have_count(366 if calendar.isleap(int(loc("#u-year").input_value())) else 365)
    expect(loc("#u-turns tbody tr")).to_have_count(30)
    page.click("#u-next")
    expect(loc("#u-turns tbody tr")).to_have_count(10)
    page.click("#u-prev")
    expect(loc("#u-turns tbody tr")).to_have_count(30)
    loc("#u-turns button").first.click()
    expect(loc("#u-detail")).to_contain_text("sample-00")
    page.click("#u-close")
    loc("#u-shape").select_option("line")
    expect(loc("#u-trend circle").first).to_be_visible()
    loc("#u-dimension").select_option("purpose")
    expect(loc("#u-ranking tbody tr")).to_have_count(2)
    loc("#u-ranking th button").first.click()
    expect(loc("#u-ranking th button").first).to_contain_text("↑")
    loc("#u-dimension").select_option("task")
    expect(loc("#u-ranking")).to_contain_text("demo-task")
    loc("#u-ranking tbody button").first.click()
    expect(loc("#u-turns tbody tr")).to_have_count(14)
    with page.expect_download() as dl:
        page.click("#u-export")
    assert len(dl.value.path().read_text(encoding="utf-8").splitlines()) == 15
    page.click("#u-reset")
    expect(loc("#u-turns tbody tr")).to_have_count(30)


def exercise_language(browser, url, width, height):
    page = browser.new_page(locale="en-US", viewport=dict(width=width, height=height))
    page.set_default_timeout(5000)
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.on("dialog", lambda dialog: dialog.accept())
    loc = page.locator
    page.goto(url)
    expect(loc("#login-form h1")).to_have_text("Sign in to the console")
    loc("#login-form .language").select_option("zh-CN")
    expect(loc("#login-form h1")).to_have_text("登录控制台")
    page.reload()
    expect(loc("html")).to_have_attribute("lang", "zh-CN")
    loc("#login-form .language").select_option("en")
    expect(loc("html")).to_have_attribute("lang", "en")
    page.fill("#login-password", "wx123456")
    page.click("#login-form button")
    expect(loc("#usage-breakdown")).to_contain_text("Reused sessions")
    expect(loc("#health-alert")).to_contain_text("15% or less")
    assert loc("#main-nav .tab").evaluate_all("tabs => tabs.map(t => t.dataset.tab)") == TABS
    for name in TABS:
        if loc("#menu-toggle").is_visible():
            page.click("#menu-toggle")
        page.click("[data-tab=" + name + "]")
        expect(loc("#tab-" + name + " h1")).to_be_visible()
        if name == "usage":
            exercise_usage(page)
        if name == "config":
            page.click("[data-group='5']")
            expect(loc("label[for=cfg-auto-quota]")).to_have_text("Automatic quota protection")
            expect(loc("#cfg-usage")).to_be_checked()
            expect(loc("#cfg-usage-step-days")).to_have_value("30")
            loc("#cfg-usage-days").fill("10")
            assert not loc("#cfg-usage-step-days").evaluate("el => el.checkValidity()")
            loc("#cfg-usage-days").fill("90")
        if name == "memory":
            expect(loc("#memory-scope")).to_contain_text("All memories")
            expect(loc("#owner-pairs summary")).to_have_text("Identity details")
            expect(loc("#owner-pairs button")).to_have_text("Unlink identities")
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), name
    page.click(".preferences summary")
    loc(".tools .language").select_option("zh-CN")
    expect(loc("#refresh-quota")).to_have_text("立即刷新额度")
    expect(loc("#demo-mode")).to_be_visible()
    assert not errors, errors
    page.close()
    print(width, height, "language OK")


def exercise(browser, url, width, height):
    page = browser.new_page(locale="zh-CN", viewport=dict(width=width, height=height), timezone_id="UTC")
    page.set_default_timeout(5000)
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.on("dialog", lambda dialog: dialog.accept())
    page.goto(url)
    expect(page.locator("#login-username")).to_have_value("admin")
    page.fill("#login-password", "wx123456")
    page.click("#login-form button")
    loc = page.locator
    expect(loc("#demo-mode")).to_be_visible()

    expect(loc("#usage-breakdown")).to_contain_text("会话复用")

    if width == 390:
        expect(loc("#quota-holds")).to_contain_text("周额度已用完")
        expect(loc("#quota-holds")).to_contain_text("预计恢复")
        with page.expect_response("**/api/quota") as released:
            page.click("#quota-holds button")
        assert released.value.ok
        expect(loc("#quota-holds")).to_contain_text("已解除本次熔断")
        with page.expect_response("**/api/quota") as refreshed:
            page.click("#refresh-quota")
        assert refreshed.value.ok
        expect(loc("#quota-holds")).to_be_hidden()

    def exhausted(route):
        response = route.fetch()
        data = response.json()
        data["monitor"]["Holds"] = [dict(Group="Gemini Models", Reason="exhausted", Windows=["5h"], CheckAt=2000000000000)]
        data["monitor"]["DefaultBlocked"] = True
        data["monitor"]["Buckets"][0]["Remaining"] = 0
        route.fulfill(response=response, json=data)

    page.route("**/api/overview", exhausted)
    page.reload()
    expect(loc("#ai-health")).to_contain_text("默认模型已暂停调用")
    expect(loc("#quota-holds")).to_contain_text("5 小时额度已用完")
    expect(loc("#refresh-quota")).to_be_visible()
    expect(loc("#quota-groups")).to_contain_text("额度已用完")
    page.unroute("**/api/overview", exhausted)
    page.reload()
    expect(loc("#ai-health")).not_to_contain_text("默认模型已暂停调用")
    expect(loc("#quota-groups")).to_contain_text("Gemini Models")

    def tab(name):
        if width == 390:
            page.click("#menu-toggle")
        page.click("[data-tab=" + name + "]")
        expect(loc("#tab-" + name + " h1")).to_be_visible()
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), name

    for theme in ["glass", "light", "dark", "system"]:
        page.click(".preferences summary")
        page.select_option("#theme", theme)
        expect(loc("html")).to_have_attribute("data-theme", "light" if theme == "system" else theme)
        for name in TABS:
            tab(name)
            if name == "usage":
                expect(loc("#u-data")).to_be_visible()
                check_usage_controls(page)
            if name == "memory":
                expect(loc("#star-canvas")).to_be_visible()
                page.click("#star-zoom-in")
                page.click("#star-fit")

    tab("config")
    page.click('.categories [data-group="0"]')
    page.click("#prompt-prefs > summary")
    page.click("#prompt-catalog > summary")
    page.click("#prompt-tool-panel > summary")
    pat = loc("#prompt-tools details").filter(has_text="wechat_pat")
    pat.locator("summary").click()
    expect(pat).to_contain_text("Participant ID")
    expect(loc("#prompt-formats")).to_contain_text("[Quoted image unavailable]")
    expect(loc("#prompt-defaults")).to_contain_text("[persona]")
    page.click("#prompt-catalog > summary")
    page.fill("#pref-style", "Keep replies concise.")
    page.click("#prompt-prefs > summary")
    for button in loc(".categories button").all():
        button.click()
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    smtp = loc('input[name="mail-method"][value="smtp"]')
    resend = loc('input[name="mail-method"][value="resend"]')
    if width == 390:
        expect(smtp).to_be_checked()
        page.fill("#cfg-smtp-host", "smtp.example.org")
        page.select_option("#cfg-smtp-encryption", "starttls")
        expect(loc("#cfg-smtp-port")).to_have_value("587")
        page.fill("#cfg-smtp-username", "test")
        page.fill("#cfg-smtp-password", "preview-smtp")
        page.fill("#cfg-smtp-from", "wx@example.org")
        resend.check()
        expect(loc("#cfg-smtp-host")).to_be_hidden()
        page.fill("#cfg-resend-key", "preview-resend")
        page.fill("#cfg-resend-from", "wx@example.net")
        page.fill("#cfg-mail-to", "one@example.org, two@example.net")
        page.check("#cfg-mail-enabled")
        expect(loc("#mail-test")).to_be_disabled()
        page.click("#save")
    expect(resend).to_be_checked()
    expect(loc("#cfg-resend-key")).to_have_value("")
    expect(loc("#cfg-resend-key")).to_have_attribute("placeholder", "已配置，留空保持不变")
    page.click("#mail-test")
    expect(loc("#mail-feedback")).to_contain_text("未实际发信")
    smtp.check()
    expect(loc("#cfg-smtp-host")).to_have_value("smtp.example.org")
    expect(loc("#cfg-smtp-password")).to_have_value("")
    expect(loc("#cfg-smtp-password")).to_have_attribute("placeholder", "已配置，留空保持不变")
    page.click("#discard")
    expect(resend).to_be_checked()
    page.click('[data-group="5"]')
    expect(loc("#cfg-auto-quota")).to_be_checked()
    page.uncheck("#cfg-auto-quota")
    page.click("#save")
    expect(loc("#ai-health")).to_contain_text("自动额度熔断已关闭")
    page.check("#cfg-auto-quota")
    page.click("#save")
    expect(loc("#ai-health")).not_to_contain_text("自动额度熔断已关闭")
    page.fill("#cfg-tts-base-url", "https://new.example.invalid")
    expect(loc("#cfg-tts-api-key-hint")).to_contain_text("请重新输入")
    page.fill("#cfg-tts-api-key", "preview-only")
    expect(loc("#cfg-tts-api-key-hint")).not_to_contain_text("请重新输入")
    page.click("#discard")
    family = loc("#cfg-agy-model-family")
    with page.expect_response("**/api/models") as refreshed:
        page.click("#refresh-models")
    assert refreshed.value.ok
    family.select_option(label="Gemini 4 Carbon")
    expect(loc("#cfg-agy-model-effort option")).to_have_count(3)
    page.click("#discard")
    for key in ["tts-api-key", "emb-key"]:
        expect(loc("#cfg-" + key)).to_have_value("")
    page.click('[data-group="2"]')
    expect(loc("#cfg-prob-value")).to_have_value("20" if width==390 else "12.5")
    page.uncheck("#cfg-prob-enabled")
    expect(loc("#cfg-prob-value")).to_be_hidden()
    page.check("#cfg-prob-enabled")
    page.fill("#cfg-prob-value", "12.5")
    page.click('[data-group="3"]')
    page.fill("#cfg-debounce", "2.5")
    page.click('[data-group="4"]')
    page.fill("#cfg-delay-min", "0.37")
    page.click('[data-group="0"]')
    expect(loc("#builtin-commands code")).to_have_text(["/help", "/reset", "/forget <记忆ID>", "/status", "/pause", "/resume"])
    expect(loc("#builtin-commands small")).to_have_text(["已准入用户"] * 3 + ["仅管理员"] * 3)
    expect(loc("#group-0 .kv-key")).to_have_count(2)
    page.fill("#search", "/status")
    expect(loc("#builtin-panel")).to_be_visible()
    expect(loc("#group-0 .kv-editor")).to_be_hidden()
    page.fill("#search", "")
    page.fill("#cfg-persona-prompt", f"隔离测试人格{width}")
    if not loc("#pref-style").is_visible():
        page.click("#prompt-prefs > summary")
    page.fill("#pref-style", "Keep replies concise.")
    with page.expect_response(lambda r: r.url.endswith("/api/config") and r.request.method=="PUT") as saved:
        page.click("#save")
    assert saved.value.ok
    page.click('[data-group="3"]')
    expect(loc("#speed")).to_have_value("")
    expect(loc("#cfg-debounce")).to_have_value("2.5")
    page.click('[data-group="2"]')
    expect(loc("#cfg-prob-value")).to_have_value("12.5")
    tab("proactive")
    owner = "native|wxid_owner_demo"
    page.select_option("#proactive-chat-select", owner)
    page.fill("#proactive-prompt", "问个好")
    page.click("#prompt-preview > summary")
    page.click("#preview-draft")
    expect(loc("#preview-text")).to_be_visible()
    assert "Draft only." in loc("#preview-text").input_value()
    assert "Keep replies concise." in loc("#preview-text").input_value()
    page.click("#preview-live")
    expect(loc("#prompt-size")).to_contain_text("主动发言")
    assert "Draft only." not in loc("#preview-text").input_value()
    page.click("#prompt-preview > summary")
    page.click("#draft-create")
    expect(loc("#draft-box")).to_be_visible()
    page.select_option("#proactive-chat-select", "native|wxid_friend_alice")
    expect(loc("#draft-box")).to_be_hidden()
    page.select_option("#proactive-chat-select", owner)
    page.click("#draft-create")
    page.fill("#draft-text", "隔离测试最终稿")
    page.click("#draft-confirm")
    expect(loc("#proactive-result")).to_contain_text("隔离测试最终稿")

    tab("tasks")
    page.click("#task-new")
    page.select_option("#task-chat-select", owner)
    page.select_option("#task-mode", "daily")
    page.fill("#task-time", "09:15")
    expect(loc("#task-next-time")).to_contain_text("09:15")
    page.select_option("#task-mode", "week")
    for day in [1, 3]:
        page.check(f'#task-week input[value="{day}"]')
    page.fill("#task-prompt", "隔离周期测试")
    page.click("#task-save")
    task = loc(".task-item").filter(has_text="隔离周期测试").first
    expect(task).to_contain_text("每周一、三 09:15")
    task.get_by_text("编辑", exact=True).click()
    expect(loc("#task-cron")).to_have_value("15 9 * * 1,3")
    page.fill("#task-prompt", "修改周期测试")
    page.click("#task-save")
    task = loc(".task-item").filter(has_text="修改周期测试").first
    for action in ["暂停", "恢复", "删除"]:
        task.get_by_text(action, exact=True).click()
    expect(task).to_have_count(0)

    tab("memory")
    expect(loc("#memory-owner")).to_contain_text("林晚星")
    expect(loc("#owner-pairs button")).to_have_text("拆分身份")
    details = loc("#owner-pairs details")
    expect(details.locator("div").first).to_be_hidden()
    details.locator("summary").click()
    expect(details.locator("div").first).to_contain_text("wxid_owner_demo")
    details.locator("summary").click()
    page.click('[data-star-filter="4"]')
    page.click("#star-relayout")
    page.click("#memory-view-list")
    loc(".memory-entry summary").first.click()
    expect(loc(".memory-entry dl").first).to_be_visible()
    page.click("#memory-add")
    page.fill("#memory-content", "隔离新增记忆")
    page.click("#memory-submit")
    loc(".memory-entry").filter(has_text="隔离新增记忆").get_by_text("更正").click()
    page.fill("#memory-content", "隔离更正记忆")
    page.click("#memory-submit")
    entry = loc(".memory-entry").filter(has_text="隔离更正记忆")
    entry.locator(".memory-forget").click()
    page.click("#memory-submit")
    expect(entry).to_have_count(0)
    with page.expect_download():
        page.click("#memory-export")
    # The isolated preview has two observed owner DMs. Exercise both transitions.
    page.click("#btn-toggle-pause")
    expect(loc("#btn-toggle-pause")).to_have_text("恢复自动回复")
    page.click("#owner-pairs button")
    expect(loc("#owner-pairs button").first).to_contain_text("合并本人身份")
    expect(loc("#memory-add")).to_be_hidden()
    page.click("#owner-pairs button")
    expect(loc("#owner-pairs button")).to_have_text("拆分身份")
    expect(loc("#memory-add")).to_be_visible()
    page.click("#btn-toggle-pause")
    expect(loc("#btn-toggle-pause")).to_have_text("紧急暂停")
    page.click("#memory-view-graph")
    expect(loc("#star-empty")).to_be_hidden()
    page.click("#star-fullscreen")
    expect(loc("#star-fullscreen")).to_have_attribute("aria-pressed", "true")
    stage = loc(".starfield-stage").bounding_box()
    assert stage["width"] == width and stage["height"] == height
    page.click('[data-star-filter="4"]')
    page.fill("#star-search", "不存在的星图关键词")
    expect(loc("#star-search-meta")).to_have_text("未找到匹配星点")
    page.fill("#star-search", "")
    page.click('[data-star-filter="all"]')
    page.click("#star-relayout")
    page.keyboard.press("Escape")
    expect(loc("#star-fullscreen")).to_have_attribute("aria-pressed", "false")

    # A real turn consumes the pending session reset. The read-only prompt preview cannot.
    tab("proactive")
    page.select_option("#proactive-chat-select", owner)
    page.fill("#proactive-prompt", "重新绑定后检查草稿")
    page.click("#draft-create")
    expect(loc("#draft-box")).to_be_visible()
    page.click("#draft-cancel")
    expect(loc("#draft-box")).to_be_hidden()

    tab("ops")
    page.check("#backup-auto")
    page.fill("#backup-hours", "1.5")
    page.click("#backup-form button")
    expect(loc("#backup-interval")).to_contain_text("1.5")
    page.click("#backup-create")
    expect(loc("#backup-status")).to_have_text("备份完成")
    loc("#backup-list button").first.click()
    expect(loc("#backup-status")).to_contain_text("校验通过")
    tab("activity")
    # The owner's history has been fenced. Unrelated chats must remain intact.
    page.select_option("#activity-chat", '["native","wxid_friend_alice"]')
    expect(loc("#activity-rows article").first).to_be_visible()
    expect(loc("#activity-rows")).to_contain_text("羽毛球")
    page.select_option("#activity-view", "errors")
    page.select_option("#error-feature", "draft")
    page.select_option("#error-category", "permission")
    page.select_option("#error-model", "preview-model")
    expect(loc("#activity-rows")).to_contain_text("run_command")
    loc("#activity-rows summary").first.click()
    expect(loc("#activity-rows")).to_contain_text("preview-01")
    page.select_option("#activity-view", "denied")
    expect(loc("#error-feature")).to_be_hidden()
    tab("native")
    page.get_by_role("button", name="通讯录", exact=True).click()
    page.get_by_role("button", name="详情", exact=True).first.click()
    expect(page.get_by_role("button", name="允许对方查看我的朋友圈 · 开启")).to_be_visible()
    page.get_by_role("button", name="表情包", exact=True).click()
    expect(loc(".sticker-filters button")).to_have_count(9)
    loc(".sticker-filters button").nth(1).click()
    expect(loc(".sticker-tile").first).to_be_visible()
    loc(".sticker-filters button").first.click()
    loc(".sticker-search summary").click()
    loc(".sticker-search input").first.fill("开心")
    loc(".sticker-search button").click()
    expect(loc(".sticker-match").first).to_contain_text("可选")
    loc(".sticker-tile.excluded button").first.click()
    expect(loc(".sticker-detail select option")).to_have_count(9)
    expect(loc(".sticker-metrics")).to_contain_text("累计发送")
    expect(loc(".sticker-detail")).to_contain_text("不自动收藏")
    page.keyboard.press("Escape")
    page.get_by_role("button", name="自动收藏", exact=True).click()
    expect(loc(".sticker-analysis")).to_contain_text("失败 2")
    page.get_by_role("button", name="使用偏好", exact=True).click()
    expect(loc("#native-body")).to_contain_text("允许发送")
    loc('[aria-label="允许的分类"]').select_option("custom")
    expect(loc(".sticker-checks input")).to_have_count(8)
    if width == 1366:
        tab("config")
        page.click('[data-group="1"]')
        page.click("#account-edit")
    else:
        page.click("#password-link")
    page.fill("#account-current", "wx123456")
    page.fill("#account-name", "tester")
    page.fill("#account-new", "preview-test-new")
    page.fill("#account-repeat", "preview-test-typo")
    page.click("#account-save")
    expect(loc("#account-error")).to_contain_text("不一致")
    if width == 390:
        page.click("#account-cancel")
    else:
        page.fill("#account-repeat", "preview-test-new")
        page.click("#account-save")
        expect(loc("#login-username")).to_have_value("tester")
        page.fill("#login-password", "wx123456")
        page.click("#login-form button")
        expect(loc("#login-error")).to_contain_text("账号或密码错误")
        page.fill("#login-password", "preview-test-new")
        page.click("#login-form button")
        expect(loc("#demo-mode")).to_be_visible()
        expect(loc("#account-user")).to_have_text("tester")
        expect(loc("#password-notice")).to_be_hidden()
    assert not errors, errors
    page.close()
    print(width, height, "OK")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp, sync_playwright() as pw:
        binary = Path(tmp) / ("wxagd.exe" if os.name == "nt" else "wxagd")
        subprocess.run(["go", "build", "-o", binary, "./cmd/wxagd"], check=True)
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            address = "127.0.0.1:" + str(sock.getsockname()[1])
        proc = subprocess.Popen([binary, "-preview", "-preview-addr", address])
        try:
            for _ in range(100):
                if proc.poll() is not None:
                    raise RuntimeError("Preview exited")
                try:
                    with socket.create_connection(("127.0.0.1", int(address.split(":")[1]))):
                        break
                except OSError:
                    time.sleep(.1)
            browser = pw.chromium.launch(executable_path=shutil.which("chromium"))
            sizes = [(390, 844), (1366, 820)]
            # Exercise both languages before the workflow tests change quota and credentials.
            for size in sizes:
                exercise_language(browser, "http://" + address, *size)
            for size in sizes:
                exercise(browser, "http://" + address, *size)
            browser.close()
        finally:
            proc.terminate()
            proc.wait(timeout=10)
