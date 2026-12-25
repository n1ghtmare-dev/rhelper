"""Local UI regression checks. Requires Playwright and its Chromium browser.

Run from the checkout with python scripts/portal_test.py. All HTTP requests
are intercepted. No server, real accounts, local agent or credentials needed.
"""

import base64
import os
from pathlib import Path
from playwright.sync_api import sync_playwright

ASSETS = Path(__file__).resolve().parents[1] / "internal" / "relay"
MIME = {
    ".html": "text/html",
    ".css": "text/css",
    ".js": "text/javascript",
    ".svg": "image/svg+xml",
    ".webp": "image/webp",
    ".ttf": "font/ttf",
}


def check(browser, width, hosted=True):
    page = browser.new_page(viewport={"width": width, "height": 800})
    page.set_default_timeout(5000)
    if width <= 375:
        page.emulate_media(reduced_motion="reduce")
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    info = {"email": True, "owner": True, "google": True, "telegram": True}
    devices = []
    replies = {
        "account/info": info,
        "account/auth/verify": {"proof": "verified", "factor": False},
        "account/auth/register": {"factor": False},
        "account/auth/reset": True,
        "account/auth/code": True,
        "account/settings/invite": {"id": "a" * 32},
        "account/link/status": {"name": "Codex · Windows", "ip": "192.0.2.1", "code": "8dec040a"},
        "account/link/cancel": {},
        "account/settings/approve": {},
        "account/settings/key": {"token": "test-key"},
        "api/login": {"token": "test-legacy"},
        "api/pair/claim": {"name": "Дом"},
        "api/devices": devices,
        "tgapi/devices": [],
    }

    def respond(route):
        path = route.request.url.removeprefix("https://relay.example.org/")
        if path == "https://telegram.org/js/telegram-web-app.js":
            route.fulfill(content_type=MIME[".js"], body='window.Telegram={WebApp:{initData:"test",ready(){},expand(){}}}')
            return
        if path in ("", "app", "install-command.js", "portal.js", "devices.js", "meadow.webp", "manrope.ttf", "portal.css"):
            asset = ASSETS / ("miniapp.html" if path == "app" else path or "admin.html")
            body = asset.read_bytes()
            if not path:
                diagram = base64.b64encode((ASSETS / "banner.svg").read_bytes())
                body = body.replace(b"{{deviceDiagram}}", b"data:image/svg+xml;base64," + diagram)
            if hosted and path in ("", "app"):
                body = body.replace(b'data-hosted="0"', b'data-hosted="1"')
            route.fulfill(body=body, content_type=MIME[asset.suffix])
            return
        if path in ("account/auth/login", "api/login"):
            assert route.request.post_data_json == {"login": "operator", "password": "test-password"}
            if path == "account/auth/login":
                route.fulfill(status=401, json={"error": "invalid credentials"})
                return
        if path == "account/auth/verify":
            if route.request.post_data_json["code"] != "12345678":
                route.fulfill(status=401, json={"error": "Код неверный или устарел."})
                return
        if path in ("account/auth/register", "account/auth/reset"):
            data = route.request.post_data_json
            assert data["proof"] == "verified" and "code" not in data
        if path == "account/auth/register":
            info.update(id="a" * 32, label="user@example.org", keys=[], grants=[], events=[])
        if path == "api/pair/claim":
            devices.append(dict(id="home", name="Дом", online=True, os="windows"))
        if path not in replies:
            errors.append("Unexpected request " + path)
            route.abort()
            return
        route.fulfill(json=replies[path])

    def mail_form():
        page.wait_for_selector("#send")
        assert not page.locator("[name=password], [name=code], #owner").count()
        page.fill("[name=email]", "user@example.org")
        page.press("[name=email]", "Enter")
        page.wait_for_selector("#resend")
        assert page.is_disabled("#resend")
        page.click(".mail-help summary")
        assert "Спам" in page.inner_text(".mail-help p")
        page.click("#previous")
        assert page.input_value("[name=email]") == "user@example.org"
        page.click("#send")
        page.fill("[name=code]", "00000000")
        page.wait_for_selector("#authError:not(:empty)")
        assert not page.locator("[name=password]").count()
        page.locator("[name=code]").evaluate("""input => {
            const clipboardData = new DataTransfer();
            clipboardData.setData('text/plain', '1234-5678');
            input.dispatchEvent(new ClipboardEvent('paste', {clipboardData, cancelable: true}));
        }""")
        page.fill("[name=password]", "short")
        page.click("button[type=submit]")
        page.wait_for_selector("#authError:not(:empty)")
        page.fill("[name=password]", "test-password")
        page.click("#reveal")
        assert page.get_attribute("[name=password]", "type") == "text"
        page.click("button[type=submit]")

    page.route("**/*", respond)
    page.goto("https://relay.example.org/#examples")
    page.wait_for_selector(".transcripts.playing")
    assert page.url.endswith("#examples")
    repo = page.get_by_role("link", name="RHelper на GitHub")
    assert repo.is_visible() and repo.get_attribute("href") == "https://github.com/n1ghtmare-dev/rhelper"
    assert repo.get_attribute("target") == "_blank"
    assert repo.bounding_box()["x"] + repo.bounding_box()["width"] <= page.locator("#enter").bounding_box()["x"]
    page.add_style_tag(content='img[src*="/banner."]{display:none!important}')
    diagram = page.locator(".demo img")
    diagram.evaluate("img => img.decode()")
    assert diagram.is_visible() and diagram.evaluate("img => img.naturalWidth === 1000")
    page.locator(".meadow").evaluate("img => img.decode()")
    chat_height = page.locator(".story-chat").bounding_box()["height"]
    for target, label in [("fileStory", "Смета_финал"), ("webStory", "Витрина"), ("printStory", "Студия")]:
        button = page.locator(f'[aria-controls="{target}"]')
        button.press("Enter")
        assert button.get_attribute("aria-pressed") == "true"
        assert label in page.inner_text(".story:not([aria-hidden])")
        assert page.locator(".story-chat").bounding_box()["height"] == chat_height
    replay = page.locator("#replayStory")
    animations = "document.querySelector('.transcripts').getAnimations({subtree:true})"
    if width <= 375:
        assert not replay.is_visible()
        assert page.evaluate(animations + ".length") == 0
    else:
        page.evaluate(animations + ".forEach(a => a.finish())")
        replay.click()
        assert page.evaluate(animations + ".some(a => a.playState === 'running')")
        page.evaluate(animations + ".forEach(a => a.finish())")
    assert page.evaluate("document.documentElement.scrollWidth") == width
    page.click("#next")
    assert "вне сети" in page.inner_text("#answer")
    page.click("#prev")
    if hosted:
        page.click("#enter")
        assert not page.locator("#owner").count()
        page.fill("[name=password]", "test-password")
        page.press("[name=password]", "Enter")
        page.wait_for_selector("[name=login][aria-invalid=true]")
        page.fill("[name=login]", "operator")
        page.press("[name=password]", "Enter")
        page.wait_for_selector("[name=password][aria-invalid=true]")
        page.click("#reset")
        assert page.input_value("[name=email]") == ""
        mail_form()
        page.wait_for_selector("#signup")
        page.keyboard.press("Escape")
    page.click("#begin")
    if hosted:
        mail_form()
    else:
        page.fill("[name=login]", "operator")
        page.fill("[name=password]", "test-password")
        page.click("button[type=submit]")
    page.wait_for_selector("[name=name]")
    page.context.grant_permissions(["clipboard-read", "clipboard-write"])
    commands = {
        "win": "irm https://relay.example.org/i | iex",
        "unix": "curl -fsSL https://relay.example.org/i.sh | sh",
    }
    for i, command in enumerate(commands.values()):
        page.select_option("#system", index=i)
        value = page.inner_text("#cmd")
        if hosted:
            assert value == command
        else:
            assert "RH_RELAY='https://relay.example.org'" in value
        page.click('[data-copy="cmd"]')
        assert page.evaluate("navigator.clipboard.readText()") == value
    page.fill("[name=code]", "123-456")
    page.fill("[name=name]", "Дом")
    page.click("button[type=submit]")
    page.click("#more")
    if hosted:
        page.click("#copyAI")
        command = page.evaluate("navigator.clipboard.readText()")
        assert command.splitlines() == page.inner_text("#aiPrompt").splitlines(), (repr(command), repr(page.inner_text("#aiPrompt")))
        assert "/connect/" + "a" * 32 in command and "test-key" not in command
        assert not page.locator("#client, #mint, #token").count()
        page.wait_for_selector("#allowAI")
        assert "8dec040a" in page.inner_text(".link-client")
        page.click("#allowAI")
        page.click("#aiDone")
        page.click("#aiBtn")
        page.click("#manualAI")
    page.select_option("#client", label="Codex")
    assert "--profile codex" in page.inner_text("#setup")
    if hosted:
        page.click("#mint")
        page.wait_for_selector("#token")
    page.click("#dismiss")
    page.get_by_role("button", name="Консоль", exact=True).click()
    page.fill(".console input", "draft")
    devices.extend([
        dict(id="server", name="Сервер", online=True, os="linux"),
        dict(id="mac", name="Мой Mac", online=False, os="darwin"),
        dict(id="paused", name="Резерв", online=True, paused=True, os="windows"),
        dict(id="guest", name="Демо", online=True, shared=True, os="windows"),
    ])
    page.evaluate("load(true)")
    assert page.input_value(".console input") == "draft"
    assert page.locator("[data-id=paused] .act").count() == 1
    assert "Консоль" not in page.inner_text("[data-id=guest]")
    assert "Экран" not in page.inner_text("[data-id=server]")
    for key, count in (("ready", 3), ("offline", 1), ("paused", 1), ("all", 5)):
        page.click(f"[data-filter={key}]")
        assert page.locator(".row:visible").count() == count
    assert page.input_value(".console input") == "draft"
    assert not page.locator("[data-id=guest] [aria-label=Консоль]").count()
    assert not page.locator("[data-id=server] [aria-label=Экран]").count()
    assert page.locator("#settingsBtn").is_visible() == hosted
    page.click("text=Свернуть")
    assert page.locator(".row").first.bounding_box()["y"] < (180 if width <= 710 else 150)
    page.keyboard.press("/")
    assert page.locator("#find").evaluate("el => el === document.activeElement")
    page.fill("#find", "linux")
    assert page.locator(".row:visible").count() == 1
    page.fill("#find", "нет совпадений")
    page.click("#clearSearch")
    assert page.locator(".row:visible").count() == 5
    page.click("[data-id=home] .icon")
    page.keyboard.press("Escape")
    assert page.locator("[data-id=home] .icon").get_attribute("aria-expanded") == "false"
    page.click("[data-id=home] .icon")
    page.click("text=Переименовать")
    page.wait_for_selector("#modal input")
    page.keyboard.press("Escape")
    page.click("[data-id=home] .primary")
    assert "Дом" in page.inner_text("#prompt")
    page.keyboard.press("Escape")
    if hosted:
        page.click("#settingsBtn")
        page.wait_for_selector("#mfa")
        for tab, selector in [("keys", "#addKey"), ("guests", "#uid"), ("history", "#history")]:
            page.click(f"[data-section={tab}]")
            page.wait_for_selector(selector)
        page.keyboard.press("Escape")
    assert page.evaluate("document.documentElement.scrollWidth") == width
    page.goto("https://relay.example.org/app")
    for os_name, command in commands.items():
        box = page.locator(f'[data-os="{os_name}"]')
        value = box.locator("code").text_content()
        if hosted:
            assert value == command
        else:
            assert "RH_RELAY='https://relay.example.org'" in value
        box.click()
        assert page.evaluate("navigator.clipboard.readText()") == value
    assert not errors, errors
    page.close()
    print("OK", width, "hosted" if hosted else "private")


if __name__ == "__main__":
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=os.getenv("CHROMIUM_PATH", pw.chromium.executable_path))
        for width in (375, 992):
            check(browser, width)
        check(browser, 1280, hosted=False)
        browser.close()
