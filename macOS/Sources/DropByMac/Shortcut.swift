import AppKit
import Carbon.HIToolbox

// 只注册这一组按键，其他键仍交给当前应用。无需监听键盘或申请辅助功能权限。
@MainActor
final class Shortcut {
    private var registration: EventHotKeyRef?
    private var handler: EventHandlerRef?
    private let action: () -> Void

    init(action: @escaping () -> Void) {
        self.action = action
    }

    private func unregister() {
        if let registration { UnregisterEventHotKey(registration) }
        if let handler { RemoveEventHandler(handler) }
        registration = nil
        handler = nil
    }

    func enable(_ enabled: Bool) -> Bool {
        unregister()
        guard enabled else { return true }

        var event = EventTypeSpec(eventClass: OSType(kEventClassKeyboard), eventKind: UInt32(kEventHotKeyPressed))
        let target = GetApplicationEventTarget()
        let status = InstallEventHandler(target, { _, event, context in
            var id = EventHotKeyID()
            guard let event, let context,
                  GetEventParameter(event, EventParamName(kEventParamDirectObject), EventParamType(typeEventHotKeyID),
                                    nil, MemoryLayout<EventHotKeyID>.size, nil, &id) == noErr,
                  id.signature == 0x44704279 else { return OSStatus(eventNotHandledErr) }
            // Carbon 把应用级事件派发到主线程。回调的持有者与应用同寿命。
            let owner = Unmanaged<Shortcut>.fromOpaque(context).takeUnretainedValue()
            MainActor.assumeIsolated { owner.action() }
            return noErr
        }, 1, &event, Unmanaged.passUnretained(self).toOpaque(), &handler)
        guard status == noErr else { return false }
        let key = EventHotKeyID(signature: 0x44704279, id: 1)
        let registered = RegisterEventHotKey(UInt32(kVK_ANSI_D), UInt32(controlKey | optionKey), key,
                                             target, 0, &registration) == noErr
        if !registered { unregister() }
        return registered
    }
}
