import { useEffect, useState } from "react";
import { CopyButton, Field, InputField, Panel } from "@flanksource/clicky-ui/components";
import { Callout } from "@flanksource/clicky-ui/data";
import { forwardCommand, validOrganization, type Setup as Settings } from "./model";

const prepare = ["gh auth refresh -h github.com -s admin:org_hook", "gh extension install cli/gh-webhook"];
const remembered = "gitwatch.organization";

function useSettings() {
  const [settings, setSettings] = useState<Settings>();
  const [error, setError] = useState("");
  useEffect(() => {
    const load = async () => {
      try {
        const response = await fetch("/api/setup");
        if (!response.ok) throw new Error(await response.text());
        setSettings(await response.json());
        setError("");
      } catch (reason) {
        setError(String(reason));
      }
    };
    void load();
    const timer = setInterval(load, 2000);
    return () => clearInterval(timer);
  }, []);
  return { settings, error };
}

export function Setup({ account }: { account?: string }) {
  const { settings, error } = useSettings();
  const [typed, setTyped] = useState(() => localStorage.getItem(remembered) ?? undefined);
  const organization = (typed ?? account ?? "").trim();
  const valid = validOrganization(organization);
  const rename = (name: string) => {
    setTyped(name);
    localStorage.setItem(remembered, name);
  };
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-density-4 p-density-4 text-sm">
      <p className="text-muted-foreground">The GitHub CLI brings the organization's events to gitwatch on this computer, so there is nothing to open to the internet or deploy. It is for development only: events sent while the command is not running are missed. gitwatch only reads. The webhook is created by gh with your own sign-in, which gitwatch never sees.</p>
      <Panel title="1. Prepare gh, once" bodyClassName="flex flex-col gap-density-3">
        <p>Let it manage the organization's webhooks, and add GitHub's forwarding extension. You need to be an owner of the organization.</p>
        {prepare.map((command) => <Command key={command} text={command} />)}
      </Panel>
      <Panel title="2. Start forwarding" bodyClassName="flex flex-col gap-density-3">
        <Field label="Organization on GitHub" htmlFor="organization" className="max-w-xs" error={organization && !valid ? "Enter only its name, as it appears after github.com/." : undefined}>
          <InputField id="organization" placeholder="acme" value={typed ?? account ?? ""} onChange={rename} invalid={Boolean(organization) && !valid} autoComplete="off" spellCheck={false} />
        </Field>
        <p>Run this in a terminal and leave it running:</p>
        {settings && <Command text={forwardCommand(valid ? organization : "<organization>", settings)} copyable={valid} />}
      </Panel>
      <Panel title="3. Wait for the first event"><div role="status"><Arrival settings={settings} error={error} /></div></Panel>
    </div>
  );
}

function Command({ text, copyable = true }: { text: string; copyable?: boolean }) {
  return (
    <div className="flex items-start justify-between gap-3 rounded-md bg-muted px-density-3 py-density-2">
      <pre className="min-w-0 font-mono text-xs/5 whitespace-pre-wrap wrap-anywhere">{text}</pre>
      {copyable && <CopyButton value={text} label="Copy the command" />}
    </div>
  );
}

function Arrival({ settings, error }: { settings?: Settings; error: string }) {
  if (error) return <Callout variant="caution" label="gitwatch does not answer">{error}</Callout>;
  if (settings?.rejectedAt) {
    return <Callout variant="caution" label="The secret does not match">An event arrived, but it was not signed with the secret above, so gitwatch did not keep it. Stop the command, copy it again and run it.</Callout>;
  }
  if (settings?.receivedAt) return <Callout variant="tip" label="It works">An event arrived and its secret matches. Next time, start gitwatch and run the same command. <a className="text-primary underline" href="#live">Open the live view</a></Callout>;
  return <Callout variant="note" label="Listening">Once the command runs, anything that happens in the organization will do, such as a push or a comment.</Callout>;
}
