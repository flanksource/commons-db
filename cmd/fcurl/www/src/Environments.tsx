import { useEffect, useRef, useState } from "react";
import { UiAdd, UiClose, UiTrash } from "@flanksource/clicky-ui/icons";
import { variables, type Environment } from "./model";

export function Environments({
  initial,
  index,
  close,
  save,
}: {
  initial: Environment[];
  index: number;
  close: () => void;
  save: (env: Environment[], i: number) => void;
}) {
  const [envs, set] = useState(initial),
    [i, select] = useState(index),
    [error, fail] = useState("");
  const env = envs[i];
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const element = dialog.current!;
    element.showModal();
    return () => element.close();
  }, []);
  function change(next: Environment) {
    set(envs.map((v, k) => (k === i ? next : v)));
  }
  return (
    <dialog ref={dialog} className="environment-dialog" aria-label="Environments" onCancel={close}>
      <form
        className="env"
        onSubmit={(e) => {
          e.preventDefault();
          try {
            envs.forEach((e) => variables(e.vars));
            if (envs.some((e) => !e.name.trim()) || new Set(envs.map((e) => e.name)).size !== envs.length)
              throw Error("Use unique environment names");
            save(envs, i);
          } catch (e) {
            fail(String(e));
          }
        }}
      >
        <div className="row">
          <h2>Environments</h2>
          <button type="button" className="push" aria-label="Close" onClick={close}>
            <UiClose />
          </button>
        </div>
        <p>Variable values stay in memory for this session. Use {"{{name}}"} in request values.</p>
        <div className="row">
          <select aria-label="Edit environment" value={i} onChange={(e) => select(+e.target.value)}>
            {envs.map((v, k) => (
              <option key={k} value={k}>
                {v.name}
              </option>
            ))}
          </select>
          <button
            type="button"
            onClick={() => {
              set([...envs, { name: "Environment " + (envs.length + 1), vars: [] }]);
              select(envs.length);
            }}
          >
            <UiAdd />
            New environment
          </button>
          <button
            type="button"
            aria-label="Delete environment"
            disabled={envs.length === 1}
            onClick={() => {
              set(envs.filter((_, k) => k !== i));
              select(0);
            }}
          >
            <UiTrash />
          </button>
        </div>
        <label>
          Environment name
          <input required value={env.name} onChange={(e) => change({ ...env, name: e.target.value })} />
        </label>
        {env.vars.map((row, j) => (
          <div key={j} className="row">
            {(["key", "value"] as const).map((field) => (
              <label key={field}>
                {field === "key" ? "Variable" : "Value"}
                <input
                  autoComplete="off"
                  type={field === "key" ? "text" : "password"}
                  required={field === "key"}
                  value={row[field]}
                  onChange={(e) =>
                    change({
                      ...env,
                      vars: env.vars.map((v, k) => (k === j ? { ...row, [field]: e.target.value } : v)),
                    })
                  }
                />
              </label>
            ))}
            <button
              aria-label="Delete variable"
              type="button"
              onClick={() => change({ ...env, vars: env.vars.filter((_, k) => k !== j) })}
            >
              <UiTrash />
            </button>
          </div>
        ))}
        {error && <p className="error">{error}</p>}
        <div className="row">
          <button type="button" onClick={() => change({ ...env, vars: [...env.vars, { key: "", value: "" }] })}>
            <UiAdd />
            Add variable
          </button>
          <button type="submit" className="primary push">Apply environment</button>
        </div>
      </form>
    </dialog>
  );
}
