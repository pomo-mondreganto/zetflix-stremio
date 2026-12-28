// swift-tools-version: 5.9
import PackageDescription

let package = Package(
    name: "ZetflixMenuBar",
    platforms: [
        .macOS(.v13),
    ],
    products: [
        .executable(name: "Zetflix", targets: ["ZetflixMenuBar"]),
    ],
    dependencies: [
        .package(url: "https://github.com/sparkle-project/Sparkle", from: "2.6.0"),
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
