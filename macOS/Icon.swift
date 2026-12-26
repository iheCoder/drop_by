import SwiftUI

// 用同一张方形原画生成各档 Mac 图标，在打包时统一留白、裁出连续圆角。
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
        NSGraphicsContext.current?.imageInterpolation = .high
        let margin = CGFloat(side) * 100 / 1024
        let rect = CGRect(x: 0, y: 0, width: side, height: side).insetBy(dx: margin, dy: margin)
        let tile = RoundedRectangle(cornerRadius: rect.width * 0.225, style: .continuous)
        let outline = NSBezierPath(cgPath: tile.path(in: rect).cgPath)

        // 阴影跟随圆角底板，不能被后面的图像裁剪掉。
        NSGraphicsContext.saveGraphicsState()
        let shadow = NSShadow()
        shadow.shadowColor = NSColor.black.withAlphaComponent(0.21)
        shadow.shadowOffset = CGSize(width: 0, height: -margin * 0.18)
        shadow.shadowBlurRadius = margin * 0.35
        shadow.set()
        outline.fill()
        NSGraphicsContext.restoreGraphicsState()

        outline.addClip()
        source.draw(in: rect)
        NSGraphicsContext.restoreGraphicsState()
        let suffix = scale == 1 ? "" : "@2x"
        let file = directory.appendingPathComponent("icon_\(point)x\(point)\(suffix).png")
        try bitmap.representation(using: .png, properties: [:])!.write(to: file)
    }
}
