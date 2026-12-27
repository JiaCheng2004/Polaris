import { useEffect, useRef, useState } from "react";
import type { Event, InteractionRequest, UsageRecord } from "@jiacheng2004/polaris";
import { useModels } from "../api/queries";
import { ErrorNote, Field, KeyVal, PageHeader, Panel } from "../components/ui";
import { useConn } from "../state/connection";

/** What the page knows about the last request. */
interface Run {
  running: boolean;
  text: string;
  provider?: string;
  model?: string;
  usage: UsageRecord[];
  problem?: string;
}

const NO_RUN: Run = { running: false, text: "", usage: [] };

export function Playground() {
  const { client } = useConn();
  const models = useModels();
  const chatModels = (models.data ?? []).filter(
    (model) => model.modality === "chat" || model.capability_flags?.chat
  );

  const [selectedModel, setSelectedModel] = useState("");
  const [system, setSystem] = useState("");
  const [prompt, setPrompt] = useState("Say hello in one sentence.");
  const [temperature, setTemperature] = useState("");
  const [run, setRun] = useState(NO_RUN);
  const controller = useRef<AbortController | null>(null);

  const model = selectedModel || chatModels[0]?.id || "";
  const stop = () => controller.current?.abort();

  // A request costs money until it is cancelled, also after leaving the page.
  useEffect(() => stop, []);

  const send = async () => {
    const { signal } = (controller.current = new AbortController());
    setRun({ ...NO_RUN, running: true });
    try {
      // Models can think for a long time before they answer. The user can stop them.
      const options = { signal, timeoutMs: Infinity };
      const events = await client.streamInteraction(createRequest(model, system, prompt, temperature), options);
      for await (const event of events) setRun((current) => applyEvent(current, event));
    } catch (error) {
      if (!signal.aborted) setRun((current) => ({ ...current, problem: (error as Error).message }));
    } finally {
      setRun((current) => ({ ...current, running: false }));
    }
  };

  return (
    <div>
      <PageHeader title="Playground" />

      <div className="grid">
        <Panel className="col-8" title="Prompt">
          <Field label="System">
            <textarea
              className="textarea"
              value={system}
              onChange={(event) => setSystem(event.target.value)}
              placeholder="Optional instructions"
              style={{ minHeight: 72 }}
            />
          </Field>
          <Field label="Message">
            <textarea
              className="textarea"
              value={prompt}
              onChange={(event) => setPrompt(event.target.value)}
              style={{ minHeight: 148 }}
            />
          </Field>
        </Panel>

        <Panel className="col-4" title="Run">
          <Field label="Model">
            <select className="select" value={model} onChange={(event) => setSelectedModel(event.target.value)}>
              {chatModels.length === 0 && <option value="">No chat models</option>}
              {chatModels.map(({ id }) => (
                <option key={id} value={id}>
                  {id}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Temperature">
            <input
              className="input mono"
              type="number"
              step="0.1"
              min="0"
              max="2"
              value={temperature}
              onChange={(event) => setTemperature(event.target.value)}
              placeholder="model default"
            />
          </Field>
          <div style={{ display: "flex", gap: 8, marginTop: 4 }}>
            <button
              type="button"
              className="btn btn-primary btn-sm"
              disabled={model === "" || prompt.trim() === "" || run.running}
              onClick={() => void send()}
              style={{ flex: 1, justifyContent: "center" }}
            >
              {run.running ? "Streaming…" : "Send"}
            </button>
            {run.running && (
              <button type="button" className="btn btn-sm" onClick={stop}>
                Stop
              </button>
            )}
          </div>

          {run.model && (
            <div style={{ marginTop: 18, borderTop: "1px solid var(--border)", paddingTop: 12 }}>
              <div className="meta" style={{ marginBottom: 6 }}>Result</div>
              <KeyVal k="provider">{run.provider}</KeyVal>
              <KeyVal k="model">{run.model}</KeyVal>
              {run.usage.map((record, index) => (
                <KeyVal key={index} k={record.dimension}>{record.quantity}</KeyVal>
              ))}
            </div>
          )}
        </Panel>

        <Panel className="col-12" title="Response">
          {models.isError && <ErrorNote title="Model catalog unavailable" message={models.error.message} />}
          {run.problem && <ErrorNote title="The request did not complete" message={run.problem} />}
          <pre
            className="mono"
            style={{
              whiteSpace: "pre-wrap",
              wordBreak: "break-word",
              fontSize: 13,
              lineHeight: 1.6,
              minHeight: 220,
              margin: 0,
              color: "var(--text-1)",
            }}
          >
            {run.text}
          </pre>
        </Panel>
      </div>
    </div>
  );
}

/** Creates a request without the settings that the user left empty. */
function createRequest(model: string, system: string, prompt: string, temperature: string): InteractionRequest {
  const request: InteractionRequest = {
    protocol_version: "v1",
    model,
    input: [
      {
        id: "message_1",
        type: "message",
        message: { role: "user", content: [{ type: "input_text", text: prompt }] },
      },
    ],
    output: { modalities: ["text"] },
  };
  if (system.trim() !== "") request.instructions = [{ type: "input_text", text: system }];
  if (temperature !== "") request.generation = { temperature: Number(temperature) };
  return request;
}

function applyEvent(run: Run, event: Event): Run {
  switch (event.type) {
    case "interaction.created":
      return { ...run, provider: event.state.resolved_provider, model: event.state.resolved_model };
    case "text.delta":
    case "refusal.delta":
      return { ...run, text: run.text + event.delta };
    case "usage.final":
      return { ...run, usage: event.usage.records ?? [] };
    case "interaction.incomplete":
      return { ...run, problem: `The response is incomplete: ${event.state.incomplete_details.reason}` };
    case "interaction.failed":
      return { ...run, problem: event.error.message };
    default:
      return run;
  }
}
