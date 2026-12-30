# Changelog

## v0.1.0 · 2026-12-30

Initial release under the MIT license.

* Capture the primary display, secondary displays, the virtual screen and
  individual HWNDs on Windows. Compose cooperating application windows on a
  named, inactive desktop in the same window station.
* Process top-down RGBA and BGRA images on any Go platform. Reuse frame
  storage, detect black images, coalesce dirty tiles and request keyframes.
* Preserve delta correctness when a slow consumer loses queued frames. Support
  cancellation, bounded shutdown waits and concurrent statistics.
* Encode full images or borrowed regions with configurable JPEG quality.
  Accept custom encoders and caller-supplied premultiplied RGBA overlays.
* Include synthetic screenbench scenarios, native test-window measurements,
  lifecycle and resize tests, and an English API guide.

Known limits include synchronous paint calls, renderer-dependent content,
application-only inactive desktop composition and Windows-only native capture.
