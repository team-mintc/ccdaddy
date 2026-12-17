// swift-tools-version:5.9
//
// CcdadKit is everything in the macOS app that is a rule rather than a
// screen: how the daemon is found and trusted, what /v1/view says, which icon
// it means, and what the widget is handed. The app and the widget link it, and
// `swift test` runs its tests without Xcode.
import PackageDescription

let package = Package(
    name: "CcdadKit",
    platforms: [.macOS(.v14)],
    products: [
        .library(name: "CcdadKit", targets: ["CcdadKit"]),
    ],
    targets: [
        .target(name: "CcdadKit"),
        .testTarget(name: "CcdadKitTests", dependencies: ["CcdadKit"]),
    ]
)
