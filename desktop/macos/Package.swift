// swift-tools-version: 6.2
import PackageDescription

// Frameworks of the system only (AppKit, SwiftUI, WebKit); no package dependency.
let package = Package(
    name: "Stackfork",
    platforms: [.macOS(.v14)],
    targets: [
        .executableTarget(name: "Stackfork", path: "Sources/Stackfork"),
        .testTarget(name: "StackforkTests", dependencies: ["Stackfork"], path: "Tests/StackforkTests"),
    ]
)
