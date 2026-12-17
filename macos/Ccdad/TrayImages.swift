import AppKit
import CcdadKit

/// The menu-bar template images, from assets/desktop/tray. The build copies
/// each state's `<state>-template@1x.png` and `@2x.png` into the app, and
/// COMBINE_HIDPI_IMAGES joins the pair into one `<state>-template.tiff` with
/// both representations, which is what is loaded here.
enum TrayImages {
    static func image(for state: TrayState) -> NSImage? {
        guard let image = Bundle.main.image(forResource: "\(state.rawValue)-template") else { return nil }
        image.isTemplate = true
        image.accessibilityDescription = "ccdad: \(state.rawValue)"
        return image
    }
}
