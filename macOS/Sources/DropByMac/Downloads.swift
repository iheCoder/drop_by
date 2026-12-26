import AppKit
import WebKit

@MainActor
final class Downloads: NSObject, WKDownloadDelegate {
    // WebKit 只接受不存在的路径。用户选择覆盖时，等新文件完整落盘才替换原件。
    private struct Save {
        let staging: URL
        let destination: URL
        let replacing: Bool
    }
    private var pending: [WKDownload: Save] = [:]

    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse,
                  suggestedFilename: String) async -> URL? {
        guard let window = download.webView?.window else { return nil }
        let panel = NSSavePanel()
        panel.nameFieldStringValue = suggestedFilename
        panel.canCreateDirectories = true
        guard await panel.beginSheetModal(for: window) == .OK, let url = panel.url else { return nil }
        let file = url.deletingLastPathComponent().appendingPathComponent(".\(UUID().uuidString).part")
        pending[download] = Save(staging: file, destination: url, replacing: FileManager.default.fileExists(atPath: url.path))
        return file
    }

    func downloadDidFinish(_ download: WKDownload) {
        guard let save = pending.removeValue(forKey: download) else { return }
        let files = FileManager.default
        do {
            if save.replacing {
                _ = try files.replaceItemAt(save.destination, withItemAt: save.staging)
            } else {
                try files.moveItem(at: save.staging, to: save.destination)
            }
        } catch {
            try? files.removeItem(at: save.staging)
            NSAlert(error: error).runModal()
        }
    }

    func download(_ download: WKDownload, didFailWithError error: Error, resumeData: Data?) {
        if let save = pending.removeValue(forKey: download) {
            try? FileManager.default.removeItem(at: save.staging)
        }
        if (error as NSError).code != NSURLErrorCancelled { NSAlert(error: error).runModal() }
    }
}
