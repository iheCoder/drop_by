import SwiftUI
import WebKit

@main
struct DropByApp: App {
    @NSApplicationDelegateAdaptor(Desktop.self) private var desktop

    var body: some Scene {
        Settings {
            ShortcutSettings(desktop: desktop)
        }
        .commands {
            CommandGroup(replacing: .newItem) {
                Button("打开 Drop By") { desktop.show() }.keyboardShortcut("0")
            }
            CommandMenu("聊天") {
                Button("切换小窗与大窗") { desktop.resize() }
                    .keyboardShortcut("m", modifiers: [.command, .shift])
                HangUpCommand(page: desktop.page)
            }
        }
    }
}

// 采集状态是网页的变化，菜单应直接观察它，不依赖窗口是否恰好重绘。
private struct HangUpCommand: View {
    @ObservedObject var page: ChatPage

    var body: some View {
        Button("挂断通话") { page.hangUp() }.disabled(!page.capturing)
    }
}

private struct ShortcutSettings: View {
    @ObservedObject var desktop: Desktop
    var body: some View {
        Form {
            Toggle("用 ⌃ ⌥ D 在其他应用中唤出或收起 Drop By", isOn: $desktop.enabled)
            if desktop.conflict {
                Text("全局快捷键注册失败。请检查其他应用是否占用，解除占用后重新开启。")
                    .foregroundStyle(.orange)
            }
            LabeledContent("切换小窗与大窗", value: "⇧ ⌘ M")
            LabeledContent("当前服务", value: desktop.page.url.absoluteString)
            Text("关闭窗口会保留聊天和通话。退出客户端会挂断电话，本机服务仍会继续运行。")
                .font(.callout).foregroundStyle(.secondary)
        }
        .formStyle(.grouped)
        .frame(width: 420)
        .fixedSize(horizontal: false, vertical: true)
    }
}

private struct WindowSwitch: View {
    @ObservedObject var desktop: Desktop
    var body: some View {
        let hint = desktop.compact ? "展开为大窗" : "切换到小窗"
        Button { desktop.resize() } label: {
            Image(systemName: desktop.compact ? "arrow.up.left.and.arrow.down.right" : "arrow.down.right.and.arrow.up.left")
                .frame(width: 30, height: 23).contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(hint)
        .help(hint + "  ⇧⌘M")
        .disabled(desktop.fullScreen)
        .padding(.trailing, 6)
    }
}

@MainActor
final class Desktop: NSObject, NSApplicationDelegate, NSWindowDelegate, ObservableObject {
    let page = ChatPage()
    private var window: NSWindow!
    private lazy var shortcut = Shortcut { [weak self] in self?.toggle() }
    @Published var enabled = UserDefaults.standard.object(forKey: "shortcut") as? Bool ?? true {
        didSet {
            UserDefaults.standard.set(enabled, forKey: "shortcut")
            conflict = !shortcut.enable(enabled)
        }
    }
    @Published var conflict = false
    @Published var compact = false
    @Published var fullScreen = false
    private var largeFrame: CGRect?
    private var smallFrame: CGRect?

    func applicationDidFinishLaunching(_ notification: Notification) {
        // 始终由同一个窗口托管同一份页面。切换大小、关窗、从 Dock 回来都不导航。
        NSApp.setActivationPolicy(.regular)
        let screen = NSScreen.main?.visibleFrame ?? .zero
        let size = CGSize(width: min(1260, screen.width * 0.92), height: min(840, screen.height * 0.9))
        window = NSWindow(contentRect: CGRect(origin: .zero, size: size),
                          styleMask: [.titled, .closable, .miniaturizable, .resizable],
                          backing: .buffered, defer: false)
        window.title = "Drop By"
        // 浮光目前始终是浅色界面，系统深色模式下也给标题栏留出连贯的拖动区域。
        window.appearance = NSAppearance(named: .aqua)
        window.titlebarAppearsTransparent = true
        window.backgroundColor = NSColor(srgbRed: 0.92, green: 0.95, blue: 0.95, alpha: 1)
        window.isReleasedWhenClosed = false
        window.tabbingMode = .disallowed
        let host = NSHostingController(rootView: ChatScreen(page: page))
        host.sizingOptions = []
        window.contentViewController = host
        window.contentMinSize = NSSize(width: 360, height: 400)
        window.setContentSize(size)
        window.center()
        window.setFrameAutosaveName("DropByChat")
        window.delegate = self
        windowDidResize(notification)

        let accessory = NSTitlebarAccessoryViewController()
        accessory.layoutAttribute = .right
        let button = NSHostingView(rootView: WindowSwitch(desktop: self))
        button.frame.size = button.fittingSize
        accessory.view = button
        window.addTitlebarAccessoryViewController(accessory)

        conflict = !shortcut.enable(enabled)
        show()
        page.load()
        if conflict {
            let alert = NSAlert()
            alert.messageText = "未能注册 ⌃⌥D"
            alert.informativeText = "请检查是否被其他应用占用。仍可用 Dock 打开聊天，在设置中重新开启快捷键。"
            alert.beginSheetModal(for: window)
        }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        show()
        return false
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        sender.orderOut(nil)
        return false
    }

    func show() {
        guard let window else { return }
        if window.isMiniaturized { window.deminiaturize(nil) }
        NSApp.unhide(nil)
        NSApp.activate(ignoringOtherApps: true)
        window.makeKeyAndOrderFront(nil)
        page.focusComposer()
    }

    private func toggle() {
        if NSApp.isActive && window.isKeyWindow && !window.isMiniaturized {
            NSApp.hide(nil)
        } else {
            show()
        }
    }

    func windowDidResize(_ notification: Notification) {
        // 对齐浮光的窄屏断点。手动拖动边框也会同步标题栏按钮。
        let narrow = window.contentLayoutRect.width <= 760
        if compact != narrow { compact = narrow }
    }

    func windowDidEnterFullScreen(_ notification: Notification) { fullScreen = true }
    func windowDidExitFullScreen(_ notification: Notification) { fullScreen = false }

    func resize() {
        guard !fullScreen, let screen = window.screen ?? NSScreen.main else { return }
        show()
        if compact { smallFrame = window.frame } else { largeFrame = window.frame }
        let destination = Self.frame(compact: !compact, previous: compact ? largeFrame : smallFrame,
                                     visible: screen.visibleFrame)
        window.setFrame(destination, display: true, animate: !NSWorkspace.shared.accessibilityDisplayShouldReduceMotion)
    }

    // 第一次小窗靠右，大窗居中。以后还给用户自己调整过的位置，并适配外接显示器的变化。
    static func frame(compact: Bool, previous: CGRect?, visible: CGRect) -> CGRect {
        var frame = previous ?? CGRect(origin: .zero, size: compact ? CGSize(width: 480, height: 720)
                                                                    : CGSize(width: 1260, height: 870))
        frame.size.width = min(frame.width, visible.width)
        frame.size.height = min(frame.height, visible.height)
        if previous == nil || !visible.intersects(frame) {
            frame.origin.x = compact ? visible.maxX - frame.width - 20 : visible.midX - frame.width / 2
            frame.origin.y = visible.midY - frame.height / 2
        }
        frame.origin.x = max(visible.minX, min(frame.minX, visible.maxX - frame.width))
        frame.origin.y = max(visible.minY, min(frame.minY, visible.maxY - frame.height))
        return frame
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        guard page.ready else { return .terminateNow }
        // 页面内还有用户没发出的附件和引用，等 WebKit 把它们写到本机再退出。
        Task {
            do {
                try await page.saveAndHangUp()
                sender.reply(toApplicationShouldTerminate: true)
            } catch {
                show()
                let alert = NSAlert(error: error)
                alert.messageText = "草稿未能保存，仍然退出？"
                alert.addButton(withTitle: "返回聊天")
                alert.addButton(withTitle: "退出")
                sender.reply(toApplicationShouldTerminate: alert.runModal() == .alertSecondButtonReturn)
            }
        }
        return .terminateLater
    }
}
