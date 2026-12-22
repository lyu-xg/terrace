import AppKit
import UserNotifications
import WebKit
import TerraceDesktopCore

@MainActor
final class Downloads: NSObject, WKDownloadDelegate {
    private var destinations: [WKDownload: URL] = [:]

    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse,
                  suggestedFilename: String) async -> URL? {
        guard let folder = FileManager.default.urls(for: .downloadsDirectory, in: .userDomainMask).first else {
            return nil
        }
        let url = DownloadName.destination(in: folder, suggested: suggestedFilename) {
            FileManager.default.fileExists(atPath: $0.path) || destinations.values.contains($0)
        }
        destinations[download] = url
        return url
    }

    func downloadDidFinish(_ download: WKDownload) {
        guard let url = destinations.removeValue(forKey: download) else { return }
        let content = UNMutableNotificationContent()
        content.title = "Download Complete"
        content.body = url.lastPathComponent
        content.categoryIdentifier = "download"
        content.userInfo = ["download": url.path]
        let request = UNNotificationRequest(identifier: UUID().uuidString, content: content, trigger: nil)
        guard let app = NSApp.delegate as? App, app.permission == "granted" else {
            NSWorkspace.shared.activateFileViewerSelecting([url])
            return
        }
        app.center.add(request) { error in
            if error != nil {
                Task { @MainActor in NSWorkspace.shared.activateFileViewerSelecting([url]) }
            }
        }
    }

    func download(_ download: WKDownload, didFailWithError error: Error, resumeData: Data?) {
        destinations.removeValue(forKey: download)
        NSApp.presentError(error)
    }
}
