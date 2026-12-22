// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "TerraceDesktop",
    platforms: [.macOS(.v14)],
    products: [
        .library(name: "TerraceDesktopCore", targets: ["TerraceDesktopCore"]),
        .executable(name: "TerraceDesktop", targets: ["TerraceDesktop"])
    ],
    targets: [
        .target(name: "TerraceDesktopCore"),
        .executableTarget(name: "TerraceDesktop", dependencies: ["TerraceDesktopCore"]),
        .testTarget(name: "TerraceDesktopTests", dependencies: ["TerraceDesktopCore"])
    ]
)
