import AppKit

// 直接沿用站点的 d. 图形，保留 Dock 图标四周的透明留白。
let source = NSImage(contentsOfFile: CommandLine.arguments[1])!
let directory = URL(fileURLWithPath: CommandLine.arguments[2])
for point in [16, 32, 128, 256, 512] {
    for scale in [1, 2] {
        let side = point * scale
        let bitmap = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: side, pixelsHigh: side,
            bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
            colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: bitmap)
        let margin = CGFloat(side) * 0.092
        let shadow = NSShadow()
        shadow.shadowColor = NSColor.black.withAlphaComponent(0.21)
        shadow.shadowOffset = CGSize(width: 0, height: -margin * 0.18)
        shadow.shadowBlurRadius = margin * 0.35
        shadow.set()
        let rect = CGRect(x: 0, y: 0, width: side, height: side).insetBy(dx: margin, dy: margin)
        source.draw(in: rect)
        NSGraphicsContext.restoreGraphicsState()
        let suffix = scale == 1 ? "" : "@2x"
        let file = directory.appendingPathComponent("icon_\(point)x\(point)\(suffix).png")
        try bitmap.representation(using: .png, properties: [:])!.write(to: file)
    }
}
