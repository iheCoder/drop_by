import Network
import SwiftUI
import WebKit

// WebKit 在窗口激活后会接管鼠标事件。只把页面预留的顶部空白交给系统拖动。
private final class WindowDragArea: NSView {
    static let height = 36
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
    override func mouseDown(with event: NSEvent) {
        window?.performDrag(with: event)
    }
}

private struct WebContent: NSViewRepresentable {
    let view: WKWebView
    func makeNSView(context: Context) -> WKWebView {
        let strip = WindowDragArea()
        strip.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(strip)
        NSLayoutConstraint.activate([
            strip.topAnchor.constraint(equalTo: view.topAnchor),
            strip.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            strip.trailingAnchor.constraint(equalTo: view.trailingAnchor),
            strip.heightAnchor.constraint(equalToConstant: CGFloat(WindowDragArea.height))
        ])
        return view
    }
    func updateNSView(_ view: WKWebView, context: Context) {}
}

struct ChatScreen: View {
    @ObservedObject var page: ChatPage
    var body: some View {
        ZStack {
            WebContent(view: page.view)
                .ignoresSafeArea(.container, edges: .top)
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

    // 调试地址沿用 Go 的本机 host:port 格式，只对本次启动有效。URL(string:) 也会
    // 接受空主机或多拼了一次 http:// 的地址，不能只根据是否返回 nil 判断。
    static func serviceURL(_ address: String?) -> URL {
        let standard = URL(string: "http://127.0.0.1:8090/")!
        guard let address, let url = URL(string: "http://\(address)/"),
              let host = url.host?.lowercased(), let port = url.port, (1...65535).contains(port),
              url.user == nil, url.password == nil, url.path == "/", url.query == nil, url.fragment == nil
        else { return standard }
        let v6 = IPv6Address(host)
        let v4 = IPv4Address(host) ?? v6?.asIPv4
        guard host == "localhost" || v4?.rawValue.first == 127 || v6?.isLoopback == true else { return standard }
        // 与 WebKit 的 location.href 一致，默认 HTTP 端口不显式保留。
        let name = v6 == nil ? host : "[\(host)]"
        return URL(string: "http://\(name)\(port == 80 ? "" : ":\(port)")/") ?? standard
    }

    override init() {
        url = Self.serviceURL(ProcessInfo.processInfo.environment["DROPBY_ADDR"])
        let config = WKWebViewConfiguration()
        config.preferences.isElementFullscreenEnabled = true
        config.mediaTypesRequiringUserActionForPlayback = []
        // 聊天数据可能晚于页面到达。只在输入框首次露出和窗口唤回时聚焦，保留搜索、编辑和选区。
        config.userContentController.addUserScript(WKUserScript(source: """
            (() => {
                // 仅在 Mac 窗口内让背景铺满标题栏。用剩余高度约束聊天区，
                // 沿用网页在宽窄窗口下各自的底部留白和通话布局。
                const style = document.createElement('style');
                style.textContent = `
                    :root body { height:100dvh; --drag-height:\(WindowDragArea.height)px; }
                    :root body:not(.voice-docked) { padding-top:var(--drag-height); }
                    :root body.voice-docked { --call-space:calc(67px + var(--drag-height)); }
                    :root #voice-island { top:calc(8px + var(--drag-height)); }
                    :root body .app { max-height:100%; }
                    /* 模态窗口相对整个视口定位，矮窗口下也要让顶部按钮避开拖动区。 */
                    :root dialog:modal {
                        top:var(--drag-height) !important;
                        max-height:calc(100dvh - var(--drag-height)) !important;
                    }
                `;
                document.head.append(style);

                const bar = document.getElementById('composer-wrap');
                const input = document.getElementById('message-input');
                if (!bar || !input) return;
                window.focusDropByComposer = () => {
                    if (document.activeElement === document.body && getSelection().isCollapsed &&
                        !document.querySelector('dialog[open], .sidebar.open, .panel-open') &&
                        input.getClientRects().length && getComputedStyle(input).visibility === 'visible') {
                        input.focus({preventScroll:true});
                    }
                };
                if (!bar.hidden) return window.focusDropByComposer();
                const observer = new MutationObserver(() => {
                    if (bar.hidden) return;
                    observer.disconnect();
                    window.focusDropByComposer();
                });
                observer.observe(bar, {attributeFilter:['hidden']});
            })();
            """, injectionTime: .atDocumentEnd, forMainFrameOnly: true))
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
        capturing = false
        NSApp.dockTile.badgeLabel = nil
        load()
    }

    func hangUp() {
        view.evaluateJavaScript("document.getElementById('hang-up')?.click()")
    }

    // 作品内部的页面、视频嵌入都交还 WebKit。点开外链和原图用系统浏览器，
    // 不能把唯一的聊天窗口替换掉，否则未发出的文字和正在进行的电话会被中断。
    enum Route: Equatable { case page, browser, download, cancel }
    static func route(home: URL, destination: URL, main: Bool?, download: Bool) -> Route {
        if download { return .download }
        if main == false { return .page }
        let scheme = destination.scheme?.lowercased()
        if main == true && destination.host == home.host && destination.port == home.port
            && scheme == home.scheme?.lowercased() && destination.path == home.path { return .page }
        switch scheme {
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

    // 互动作品的 window.open 可能直接请求新窗口，沿用普通外链的处理方式。
    // 不创建第二个 WebView，也不改变作品 iframe 原有的沙箱权限。
    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration,
                 for action: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        if let target = action.request.url,
           Self.route(home: url, destination: target, main: nil, download: action.shouldPerformDownload) == .browser {
            NSWorkspace.shared.open(target)
        }
        return nil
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
