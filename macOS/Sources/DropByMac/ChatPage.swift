import SwiftUI
import WebKit

private struct WebContent: NSViewRepresentable {
    let view: WKWebView
    func makeNSView(context: Context) -> WKWebView { view }
    func updateNSView(_ view: WKWebView, context: Context) {}
}

struct ChatScreen: View {
    @ObservedObject var page: ChatPage
    var body: some View {
        ZStack {
            WebContent(view: page.view)
            if let reason = page.problem {
                ContentUnavailableView {
                    Label("暂时连不上 Drop By", systemImage: "bubble.left.and.exclamationmark.bubble.right")
                } description: {
                    Text("请确认本机聊天服务正在运行。\n\(page.url.absoluteString)\n\(reason)")
                        .textSelection(.enabled)
                } actions: {
                    Button("重新连接") { page.load() }.keyboardShortcut(.defaultAction)
                }
                .background(.background)
            } else if !page.ready {
                ProgressView("正在打开 Drop By…").frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background(.background)
            }
        }
    }
}

@MainActor
final class ChatPage: NSObject, ObservableObject, WKNavigationDelegate, WKUIDelegate {
    let url: URL
    let view: WKWebView
    @Published private(set) var ready = false
    @Published private(set) var problem: String?
    @Published private(set) var capturing = false
    private var observation: NSKeyValueObservation?
    private let downloads = Downloads()

    override init() {
        // 和已有 Go 服务使用同一回环地址。所有相对 API、SSE 和作品 iframe 继续同源。
        let address = ProcessInfo.processInfo.environment["DROPBY_ADDR"] ?? "127.0.0.1:8090"
        url = URL(string: "http://\(address)/") ?? URL(string: "http://127.0.0.1:8090/")!
        let config = WKWebViewConfiguration()
        config.preferences.isElementFullscreenEnabled = true
        config.mediaTypesRequiringUserActionForPlayback = []
        let controller = config.userContentController
        if let file = Bundle.main.url(forResource: "Session", withExtension: "js"),
           let script = try? String(contentsOf: file, encoding: .utf8) {
            let source = Self.sessionSource(script, for: url, arguments: CommandLine.arguments)
            controller.addUserScript(WKUserScript(source: source, injectionTime: .atDocumentStart,
                                                   forMainFrameOnly: true))
        }
        view = WKWebView(frame: .zero, configuration: config)
        super.init()
        view.navigationDelegate = self
        view.uiDelegate = self
        // 窗口收起时，仍然让用户知道麦克风在用。以实际采集状态为准。
        observation = view.observe(\.microphoneCaptureState, options: [.new]) { [weak self] _, _ in
            Task { @MainActor in
                guard let self else { return }
                self.capturing = self.view.microphoneCaptureState != .none
                NSApp.dockTile.badgeLabel = self.capturing ? "通话中" : nil
            }
        }
    }

    static func sessionSource(_ script: String, for url: URL, arguments: [String]) -> String {
        // 可选的一次性迁移。只接收调用者指定的 Drop By 状态文件，客户端不扫描浏览器。
        var seed: [String:String] = [:]
        if let i = arguments.firstIndex(of: "--import-state"), i + 1 < arguments.count,
           let data = try? Data(contentsOf: URL(fileURLWithPath: arguments[i + 1])),
           let items = try? JSONDecoder().decode([String:String].self, from: data) {
            seed = items.filter { key, _ in
                ["dropby-room", "dropby-seen", "dropby-read-reply-notices", "dropby-artifact-since",
                 "dropby.memory_desk.v1"].contains(key)
                    || ["dropby-artifact-read:", "dropby-artifact-place:", "dropby-app-slot:", "dropby-draft:"]
                        .contains { key.hasPrefix($0) }
            }
        }
        let spec = try! JSONSerialization.data(withJSONObject: [url.absoluteString, seed] as [Any])
        return "((home, seed) => {\n\(script)\n})(...\(String(decoding: spec, as: UTF8.self)));"
    }

    func load() {
        problem = nil
        ready = false
        view.load(URLRequest(url: url, cachePolicy: .reloadIgnoringLocalCacheData))
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation!) {
        // 聊天页面已经到了，第三方图片和播放器加载慢时也不遮住输入框。
        ready = true
        problem = nil
    }

    func focusComposer() {
        guard ready else { return }
        view.evaluateJavaScript("window.focusDropByComposer?.()")
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        if (error as NSError).code != NSURLErrorCancelled { problem = error.localizedDescription }
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        self.webView(webView, didFailProvisionalNavigation: navigation, withError: error)
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        load()
    }

    func hangUp() {
        view.evaluateJavaScript("document.getElementById('hang-up')?.click()")
    }

    func saveAndHangUp() async throws {
        _ = try await view.callAsyncJavaScript("await window.saveDropBySession?.()", in: nil, contentWorld: .page)
    }

    // 作品内部的页面、视频嵌入都交还 WebKit。点开外链和原图用系统浏览器，
    // 不能把唯一的聊天窗口替换掉，否则未发出的文字和正在进行的电话会被中断。
    enum Route: Equatable { case page, browser, download, cancel }
    static func route(home: URL, destination: URL, main: Bool?, download: Bool) -> Route {
        if download { return .download }
        if main == false { return .page }
        if main == true && destination.host == home.host && destination.port == home.port
            && destination.scheme == home.scheme && destination.path == home.path { return .page }
        switch destination.scheme {
        case "http", "https", "mailto": return .browser
        case "blob", "data": return .download
        default: return .cancel
        }
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        guard let target = action.request.url else { return .cancel }
        switch Self.route(home: url, destination: target, main: action.targetFrame?.isMainFrame,
                          download: action.shouldPerformDownload) {
        case .page:
            // 主页左上角的链接也指向主页。避免一次点击重新创建整个聊天、挂断正在进行的电话。
            if action.navigationType == .linkActivated && target == url && action.targetFrame?.isMainFrame == true {
                focusComposer()
                return .cancel
            }
            return .allow
        case .browser: NSWorkspace.shared.open(target); return .cancel
        case .download: return .download
        case .cancel: return .cancel
        }
    }

    func webView(_ webView: WKWebView, decidePolicyFor response: WKNavigationResponse) async -> WKNavigationResponsePolicy {
        let disposition = (response.response as? HTTPURLResponse)?.value(forHTTPHeaderField: "Content-Disposition")
        return disposition?.lowercased().hasPrefix("attachment") == true || !response.canShowMIMEType ? .download : .allow
    }

    func webView(_ webView: WKWebView, navigationAction: WKNavigationAction, didBecome download: WKDownload) {
        download.delegate = downloads
    }

    func webView(_ webView: WKWebView, navigationResponse: WKNavigationResponse, didBecome download: WKDownload) {
        download.delegate = downloads
    }

    func webView(_ webView: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters,
                 initiatedByFrame frame: WKFrameInfo) async -> [URL]? {
        guard let window = webView.window else { return nil }
        let picker = NSOpenPanel()
        picker.allowsMultipleSelection = parameters.allowsMultipleSelection
        picker.canChooseDirectories = parameters.allowsDirectories
        return await picker.beginSheetModal(for: window) == .OK ? picker.urls : nil
    }

    // 系统检查麦克风权限，WebKit 再按请求来源提示。启动应用不会主动请求权限。
    func webView(_ webView: WKWebView, decideMediaCapturePermissionsFor origin: WKSecurityOrigin,
                 initiatedBy frame: WKFrameInfo, type: WKMediaCaptureType) async -> WKPermissionDecision {
        .prompt
    }

    private func dialog(_ text: String, cancel: Bool) -> NSAlert {
        let alert = NSAlert()
        alert.messageText = text
        alert.addButton(withTitle: "确定")
        if cancel { alert.addButton(withTitle: "取消") }
        return alert
    }

    func webView(_ webView: WKWebView, runJavaScriptAlertPanelWithMessage message: String,
                 initiatedByFrame frame: WKFrameInfo) async {
        dialog(message, cancel: false).runModal()
    }

    func webView(_ webView: WKWebView, runJavaScriptConfirmPanelWithMessage message: String,
                 initiatedByFrame frame: WKFrameInfo) async -> Bool {
        dialog(message, cancel: true).runModal() == .alertFirstButtonReturn
    }

    func webView(_ webView: WKWebView, runJavaScriptTextInputPanelWithPrompt prompt: String, defaultText: String?,
                 initiatedByFrame frame: WKFrameInfo) async -> String? {
        let alert = dialog(prompt, cancel: true)
        let input = NSTextField(string: defaultText ?? "")
        input.frame.size = NSSize(width: 300, height: 24)
        alert.accessoryView = input
        alert.window.initialFirstResponder = input
        return alert.runModal() == .alertFirstButtonReturn ? input.stringValue : nil
    }
}
