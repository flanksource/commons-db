import { createRoot } from "react-dom/client";
import { DensityProvider, ThemeProvider } from "@flanksource/clicky-ui/hooks";
import "./tailwind.css";
import { App } from "./App";

createRoot(document.getElementById("root")!).render(<ThemeProvider><DensityProvider><App /></DensityProvider></ThemeProvider>);
