# pdf-presenter

`pdf-presenter` is a very simple, self-contained presentation tool built in Go. It provides presenter mode which mimics Microsoft PowerPoint's Presenter Mode for handling PDF files generated from Typst templates or local image sequences. 

The application compiles into a single portable binary that hosts a local architecture to sync a synchronized Presenter Console and a dedicated Audience Window.

---

## Features

- Displays console for the presenter with notes, timer and preview for next slide
- Displays a separate window for the audience with the current slide

---

## Installation and Setup

## Prerequisites

- [Go](https://go.dev/dl/)
- [Typst](https://typst.app/) (or use your own PDF files)

### Compiling the Binary

To compile into a standalone binary (no external Go dependencies):

```bash
go build -o pdf-presenter .        # Linux / macOS
go build -o pdf-presenter.exe .    # Windows
```

### Running the Tests

```bash
go test -race ./...
```

### Compile test pdf

To compile a test PDF from Typst, you can use the following command:

```bash
typst compile test.typ test.pdf
```

---

## Usage Configuration

You can run the application directly through the Go toolchain or execute your compiled binary.

### Execution

```bash
# dev
go run . -pdf ./test.pdf -notes ./test.json
# standalone
pdf-presenter.exe -pdf ./test.pdf -notes ./test.json
```

### CLI Flags

The application exposes granular control over presentation parameters:

| Flag                    | Type    | Default  | Description                                                                                                           |
| :---------------------- | :------ | :------- | :-------------------------------------------------------------------------------------------------------------------- |
| `-pdf`                  | string  | `""`     | Path to the target PDF slide deck.                                                                                    |
| `-notes`                | string  | `""`     | Path to the structured JSON speaker notes file.                                                                       |
| `-images`               | string  | `""`     | Directory of pre-rendered slide images (alternative to PDF).                                                          |
| `-mode`                 | string  | auto     | Runtime asset target: `pdf` or `images`. Defaults to `pdf` when `-pdf` is given, otherwise `images`.                 |
| `-port`                 | int     | `6767`   | Local TCP port for the embedded server (tries the next 9 ports if taken).                                             |
| `-open-presenter`       | bool    | `true`   | Automatically trigger the browser initialization for the presenter window.                                            |
| `-open-audience`        | bool    | `true`   | Automatically trigger the browser initialization for the audience window.                                             |
| `-audience-fullscreen`  | bool    | `true`   | Force browser structures to launch the audience viewport in full-screen mode.                                         |
| `-hide-audience-hint`   | bool    | `true`   | Hide the "F = fullscreen" hint in the audience window.                                                                |
| `-browser`              | string  | `"auto"` | Select targeting logic: `auto`, `chromium`, `ungoogled-chromium`, `chrome`, `edge`, `brave`, `firefox`, or `default`. Works on Windows, Linux and macOS; falls back to the system default browser. |
| `-audience-width`       | int     | `1280`   | Audience window width when not fullscreen.                                                                            |
| `-audience-height`      | int     | `720`    | Audience window height when not fullscreen.                                                                           |
| `-presenter-width`      | int     | `1400`   | Presenter window width.                                                                                               |
| `-presenter-height`     | int     | `900`    | Presenter window height.                                                                                              |
| `-timer-font`           | int     | `22`     | Font sizing in pixels for the presentation timer layout.                                                              |
| `-notes-font`           | int     | `19`     | Font sizing in pixels for the speaker notes text panel.                                                               |
| `-presenter-current-fr` | float64 | `1.65`   | Grid fractional width allocation for the current slide view.                                                          |
| `-presenter-next-fr`    | float64 | `0.85`   | Grid fractional width allocation for the next slide preview.                                                          |

---

## Document and Asset Formats

### Speaker Notes Schema

Speaker notes must follow a standard JSON object structure, where keys represent explicit **1-based slide numbers** mapped to their text content. The slide count always comes from the PDF (or the number of images); notes for slides past the end are reported as a warning.

```json
{
  "1": "Welcome the audience and introduce the presentation framework.",
  "2": "Break down architectural scaling bottlenecks. Do not dwell on implementation details.",
  "3": "Q&A transition buffer panel."
}
```

### Keyboard Shortcuts

Both windows capture specific keyboard events to provide standard presentation remote compatibility:

* **Next Slide:** `ArrowRight`, `ArrowDown`, `Spacebar`, `PageDown`
* **Previous Slide:** `ArrowLeft`, `ArrowUp`, `Backspace`, `PageUp`
* **First Slide:** `Home`
* **Last Slide:** `End`
* **Toggle Viewport Fullscreen:** `F`
* **Reset Presentation Timer:** `R` (Presenter Console only)

Shortcuts are ignored while Ctrl, Alt or Cmd is held, so browser shortcuts such as `Ctrl+R` keep working.