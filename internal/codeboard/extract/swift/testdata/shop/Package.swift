// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "Shop",
    targets: [
        .target(name: "ShopKit", path: "Sources/Kit"),
        .executableTarget(name: "ShopApp", dependencies: ["ShopKit"]),
        .testTarget(name: "ShopKitTests", dependencies: ["ShopKit"]),
    ]
)
