import Testing
import WebKit
@testable import DropByMac

@MainActor
struct MacTests {
    @Test func switchDisplays() {
        // 用户自己挪过小窗。原屏还在就保留位置，拔掉屏幕则回到新屏幕可见区域。
        let original = CGRect(x: -1120, y: 150, width: 440, height: 540)
        let left = CGRect(x: -1440, y: 24, width: 1440, height: 860)
        #expect(Desktop.frame(compact: true, previous: original, visible: left) == original)
        let right = CGRect(x: 0, y: 30, width: 1050, height: 640)
        #expect(right.contains(Desktop.frame(compact: true, previous: original, visible: right)))
        #expect(right.contains(Desktop.frame(compact: false, previous: nil, visible: right)))
        #expect(Desktop.frame(compact: true, previous: nil, visible: right).width < 760)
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
        #expect(route("https://example.org", main: false) == .page)
        #expect(route("/api/artifacts/one/preview", main: false) == .page)
        #expect(route("/api/artifacts/one/download", download: true) == .download)
        #expect(route("/api/chat-media/file/id/0", main: nil, download: true) == .download)
        #expect(route("http://127.0.0.1:8082/") == .browser)
    }

    @Test func restoreAcrossWebViews() async throws {
        // 用两个真正的 WebKit 页面模拟正常退出和重开。只共用这次测试的临时站点数据。
        _ = NSApplication.shared
        // 非持久化的 WebKit 存储不支持 IndexedDB 写入 File。每次用一个新的独立站点目录。
        let id = UUID()
        do {
            try await roundTrip(in: WKWebsiteDataStore(forIdentifier: id))
        } catch {
            try? await removeStore(id)
            throw error
        }
        try await removeStore(id)
    }

    // WKWebView 释放后，网络进程仍需一点时间关闭文件。
    private func removeStore(_ id: UUID) async throws {
        for _ in 0..<20 {
            try await Task.sleep(for: .milliseconds(100))
            if (try? await WKWebsiteDataStore.remove(forIdentifier: id)) != nil { return }
        }
        try await WKWebsiteDataStore.remove(forIdentifier: id)
    }

    private func roundTrip(in store: WKWebsiteDataStore) async throws {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = store
        let url = URL(string: "http://127.0.0.1:17654/")!
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let js = try String(contentsOf: root.appendingPathComponent("Session.js"), encoding: .utf8)
        let seed = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: seed) }
        try JSONEncoder().encode(["dropby-room": "group", "dropby-artifact-since": "100",
                                  "dropby-artifact-read:a": "2", "unrelated": "ignore"]).write(to: seed)
        let source = ChatPage.sessionSource(js, for: url, arguments: ["test", "--import-state", seed.path])
        config.userContentController.addUserScript(WKUserScript(source: source,
            injectionTime: .atDocumentStart, forMainFrameOnly: true))

        // 保留与网页一致的草稿结构和载入时机。页面没有外部资源，不连接真实聊天服务。
        func page() async throws -> WKWebView {
            let view = WKWebView(frame: CGRect(x: 0, y: 0, width: 480, height: 580), configuration: config)
            view.loadHTMLString("""
                <input id="search"><footer id="composer-wrap" hidden><textarea id="message-input"></textarea></footer>
                <button id="hang-up"></button>
                <script>
                const $ = id => document.getElementById(id), drafts = new Map();
                const selected = localStorage.getItem('dropby-room');
                let replyTo, boardDraft, artifactQuoteDraft, files;
                const skillPicker = {restore(){}};
                function rememberReading(){} function rememberDraft(){} function sizeComposer(){}
                function renderReply(){} function setImageDraft(f){files=f}
                </script>
                """, baseURL: url)
            for _ in 0..<200 {
                if !view.isLoading && view.url != nil { break }
                try await Task.sleep(for: .milliseconds(20))
            }
            #expect(!view.isLoading)
            return view
        }

        let first = try await page()
        let seeded = try await first.evaluateJavaScript("selected === 'group' && !localStorage.getItem('unrelated')")
        #expect(seeded as? Bool == true)
        _ = try await first.callAsyncJavaScript("""
            // 模拟聊天请求晚于本地读档完成，并验证切回应用时不会抢走搜索焦点。
            await window.saveDropBySession();
            $('composer-wrap').hidden=false;
            await Promise.resolve();
            if (document.activeElement !== $('message-input')) throw Error('初次显示未聚焦');
            $('search').focus();
            window.focusDropByComposer();
            if (document.activeElement !== $('search')) throw Error('重新唤出时打断了搜索');
            const bytes = new File(['截图字节'], '截图.jpg', {type:'image/jpeg'});
            const quote = {artifact_id:'a'};
            Object.defineProperty(quote, 'snapshot', {value:{file:bytes,notes:[1]}});
            drafts.set('group',{body:'还没发',images:[bytes],skills:[],boards:[{id:'paper'}],artifact:quote});
            drafts.set('direct',{body:'私聊另存',images:[],skills:[],boards:[]});
            localStorage.setItem('dropby-artifact-read:a','4');
            sessionStorage.setItem('dropby-draft:group:a','未保存的修改');
            await window.saveDropBySession();
            """, in: nil, contentWorld: .page)

        // 新页面要有完整附件且不会把 snapshot 随正文序列化。旧进度不能覆盖新读到的版本。
        let second = try await page()
        let result = try await second.callAsyncJavaScript("""
            await window.saveDropBySession();
            return [$('message-input').value, drafts.get('direct')?.body, await files[0].text(),
                await artifactQuoteDraft.snapshot.file.text(), JSON.stringify(artifactQuoteDraft),
                boardDraft[0].id, localStorage.getItem('dropby-artifact-read:a'),
                sessionStorage.getItem('dropby-draft:group:a')];
            """, in: nil, contentWorld: .page)
        #expect(result as? [String] == ["还没发","私聊另存","截图字节","截图字节",
                                        "{\"artifact_id\":\"a\"}","paper","4","未保存的修改"])
    }
}
