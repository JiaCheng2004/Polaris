import { ArrowLeft } from "@phosphor-icons/react";
import { Link, useLocation } from "react-router";

export function NotFound() {
  const location = useLocation();

  return (
    <section className="not-found" aria-labelledby="not-found-title">
      <div className="not-found-code" aria-hidden>404</div>
      <h1 id="not-found-title">Page not found</h1>
      <p>
        The console does not have a page at <code>{location.pathname}</code>.
      </p>
      <Link className="btn btn-primary" to="/overview">
        <ArrowLeft size={16} aria-hidden />
        Return to overview
      </Link>
    </section>
  );
}
