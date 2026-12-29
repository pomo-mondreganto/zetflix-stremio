// swift-tools-version: 6.3
import PackageDescription

let package = Package(
    name: "ZetflixMenuBar",
    platforms: [
        .macOS(.v26),
    ],
    products: [
        .executable(name: "Zetflix", targets: ["ZetflixMenuBar"]),
    ],
    dependencies: [
        .package(url: "https://github.com/sparkle-project/Sparkle", from: "2.11.1"),
    ],
    targets: [
        .executableTarget(
            name: "ZetflixMenuBar",
            dependencies: [
                .product(name: "Sparkle", package: "Sparkle"),
            ],
            path: "Sources/ZetflixMenuBar"
        ),
    ]
)
