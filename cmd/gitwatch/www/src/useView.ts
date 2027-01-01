import { useEffect, useState } from "react";
import { receive, type Message, type View } from "./model";

const names = ["snapshot", "rows", "overview"] as const;

/** Follows the server. The browser connects again by itself, and then gets a new snapshot. */
export function useView(): { view: View; lost: boolean } {
  const [view, setView] = useState<View>({ rows: new Map() });
  const [lost, setLost] = useState(false);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    const source = new EventSource("/api/stream");
    let retry: ReturnType<typeof setTimeout>;
    source.onopen = () => setLost(false);
    source.onerror = () => {
      setLost(true);
      // It gives up for good when the server answers with an error.
      if (source.readyState === EventSource.CLOSED) retry = setTimeout(() => setAttempt((count) => count + 1), 3000);
    };
    for (const name of names) {
      source.addEventListener(name, (event) => {
        const message = { name, data: JSON.parse(event.data) } as Message;
        setView((view) => receive(view, message));
      });
    }
    return () => {
      clearTimeout(retry);
      source.close();
    };
  }, [attempt]);
  return { view, lost };
}

export function useNow(): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, []);
  return now;
}
