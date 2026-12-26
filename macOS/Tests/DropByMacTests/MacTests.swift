import Testing
import WebKit
@testable import DropByMac

@MainActor
struct MacTests {
    @Test func serviceAddress() {
        let standard = "http://127.0.0.1:8090/"
        for invalid in [nil, "", ":8091", "http://127.0.0.1:8091", "localhost:99999", "example.org:8091", "127.0.0.1:8091/a"] {
            #expect(ChatPage.serviceURL(invalid).absoluteString == standard)
        }
        for address in ["localhost:8768", "127.0.0.2:8768", "[::1]:8768"] {
            #expect(ChatPage.serviceURL(address).absoluteString == "http://\(address)/")
        }
        #expect(ChatPage.serviceURL("localhost:80").absoluteString == "http://localhost/")
    }

    @Test func linksAndFrames() {
        // 同一地址可能是页面内的播放器，也可能是用户点开的链接，区别在目标窗口。
        let home = URL(string: "http://127.0.0.1:8081/")!
        func route(_ link: String, main: Bool? = true, download: Bool = false) -> ChatPage.Route {
            ChatPage.route(home: home, destination: URL(string: link, relativeTo: home)!.absoluteURL,
                           main: main, download: download)
        }
        #expect(route("/#message-input") == .page)
        #expect(route("https://example.org", main: nil) == .browser)
        #expect(route("HTTPS://example.org", main: nil) == .browser)
        #expect(route("mailto:someone@example.org", main: nil) == .browser)
        #expect(route("about:blank", main: nil) == .cancel)
        #expect(route("https://example.org", main: false) == .page)
        #expect(route("/api/artifacts/one/preview", main: false) == .page)
        #expect(route("/api/artifacts/one/download", download: true) == .download)
        #expect(route("/api/chat-media/file/id/0", main: nil, download: true) == .download)
        #expect(route("http://127.0.0.1:8082/") == .browser)
    }

    @Test func focusComposer() async throws {
        // 首次打开要等聊天载入，唤回窗口时不能打断搜索。
        _ = NSApplication.shared
        let page = ChatPage()
        page.view.loadHTMLString("""
            <input id="search"><footer id="composer-wrap" hidden><textarea id="message-input"></textarea></footer>
            """, baseURL: page.url)
        for _ in 0..<200 {
            if !page.view.isLoading && page.ready { break }
            try await Task.sleep(for: .milliseconds(20))
        }
        let focused = try await page.view.callAsyncJavaScript("""
            document.getElementById('composer-wrap').hidden = false;
            await Promise.resolve();
            return document.activeElement.id;
            """, in: nil, contentWorld: .page)
        #expect(focused as? String == "message-input")
        _ = try await page.view.evaluateJavaScript("document.getElementById('search').focus()")
        page.focusComposer()
        let active = try await page.view.evaluateJavaScript("document.activeElement.id")
        #expect(active as? String == "search")
    }
}
