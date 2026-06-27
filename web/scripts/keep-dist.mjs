// Recreates web/dist/.gitkeep after each Vite build. Vite's emptyOutDir wipes
// the directory, deleting the committed placeholder that `go:embed all:dist`
// relies on (so a fresh checkout that hasn't built still compiles). Run as the
// npm `postbuild` step.
import { writeFileSync, mkdirSync } from "node:fs";

mkdirSync("dist", { recursive: true });
writeFileSync("dist/.gitkeep", "");
