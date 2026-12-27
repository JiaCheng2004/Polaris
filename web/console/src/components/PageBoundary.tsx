import { Component, type ReactNode } from "react";
import { ErrorNote } from "./ui";

interface State {
  error: Error | null;
}

/** Shows an error in place of a page that fails, for example on data it does not expect. */
export class PageBoundary extends Component<{ children: ReactNode }, State> {
  override state: State = { error: null };

  static getDerivedStateFromError(error: Error): State {
    return { error };
  }

  override render() {
    const { error } = this.state;
    return error ? <ErrorNote title="This page cannot be shown" message={error.message} /> : this.props.children;
  }
}
