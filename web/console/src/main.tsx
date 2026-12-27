import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { QueryClientProvider } from "@tanstack/react-query";
import { BrowserRouter } from "react-router";
import { createQueryClient } from "./api/queryClient";
import { App } from "./app";
import { ToastProvider } from "./components/Toast";
import { ConnectionProvider } from "./state/connection";
import { removeStoredCredential } from "./state/storage";
import { ThemeProvider } from "./state/theme";
import "./design/tokens.css";
import "./design/base.css";

removeStoredCredential();

const root = document.getElementById("root");
if (!root) throw new Error("#root not found");

createRoot(root).render(
  <StrictMode>
    <ThemeProvider>
      <QueryClientProvider client={createQueryClient()}>
        <ToastProvider>
          <ConnectionProvider>
            <BrowserRouter>
              <App />
            </BrowserRouter>
          </ConnectionProvider>
        </ToastProvider>
      </QueryClientProvider>
    </ThemeProvider>
  </StrictMode>
);
