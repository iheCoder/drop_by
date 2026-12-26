// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "DropByMac",
    platforms: [.macOS(.v14)],
    targets: [
        .executableTarget(name: "DropByMac"),
        .testTarget(name: "DropByMacTests", dependencies: ["DropByMac"]),
    ]
)
