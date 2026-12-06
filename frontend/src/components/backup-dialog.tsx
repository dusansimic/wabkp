import { useForm } from "@tanstack/react-form";
import { format } from "date-fns";
import { CalendarIcon, TriangleAlertIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Calendar } from "@/components/ui/calendar";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Label } from "@/components/ui/label";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Switch } from "@/components/ui/switch";
import {
  CONTENT_OPTIONS,
  type BackupFormValues,
  type ModeValue,
  toggleKind,
  validateRange,
} from "@/lib/jobs";

const MODES: { value: ModeValue; label: string; text: string }[] = [
  {
    value: "continuous",
    label: "Continuous",
    text: "Save the history now. Then keep saving new messages as they arrive.",
  },
  {
    value: "snapshot",
    label: "Snapshot",
    text: "Save the history one time. Stop when it is done.",
  },
];

interface Props {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description?: string;
  submitLabel: string;
  initial: BackupFormValues;
  /** Throw or reject to keep the dialog open. */
  onSubmit: (values: BackupFormValues) => Promise<void>;
}

/** The dialog to start or change backup jobs (plan 11, chats page). */
export function BackupDialog({
  open,
  onOpenChange,
  title,
  description,
  submitLabel,
  initial,
  onSubmit,
}: Props) {
  const form = useForm({
    defaultValues: initial,
    onSubmit: async ({ value }) => {
      try {
        await onSubmit(value);
        onOpenChange(false);
      } catch {
        // The caller shows the error. The dialog stays open.
      }
    },
  });

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90svh] overflow-y-auto sm:max-w-lg">
        <form
          className="space-y-5"
          onSubmit={(e) => {
            e.preventDefault();
            e.stopPropagation();
            void form.handleSubmit();
          }}
        >
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            {description && <DialogDescription>{description}</DialogDescription>}
          </DialogHeader>

          <form.Field name="mode">
            {(field) => (
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium">Mode</legend>
                <RadioGroup
                  value={field.state.value}
                  onValueChange={(v) => field.handleChange(v as ModeValue)}
                >
                  {MODES.map((m) => (
                    <div key={m.value} className="flex items-start gap-2">
                      <RadioGroupItem value={m.value} id={`mode-${m.value}`} className="mt-0.5" />
                      <Label
                        htmlFor={`mode-${m.value}`}
                        className="flex flex-col items-start gap-0.5"
                      >
                        <span>{m.label}</span>
                        <span className="text-xs font-normal text-muted-foreground">{m.text}</span>
                      </Label>
                    </div>
                  ))}
                </RadioGroup>
              </fieldset>
            )}
          </form.Field>

          <form.Field name="kinds">
            {(field) => (
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium">What to save</legend>
                <div className="grid gap-2 sm:grid-cols-2">
                  {CONTENT_OPTIONS.map((o) => {
                    const id = `kind-${o.kind}`;
                    return (
                      <div key={o.kind} className="flex items-start gap-2">
                        <Checkbox
                          id={id}
                          className="mt-0.5"
                          checked={field.state.value.includes(o.kind)}
                          disabled={o.locked}
                          onCheckedChange={(v) =>
                            field.handleChange(toggleKind(field.state.value, o.kind, v === true))
                          }
                        />
                        <Label htmlFor={id} className="flex flex-col items-start gap-0.5">
                          <span>{o.label}</span>
                          {o.hint && (
                            <span className="text-xs font-normal text-muted-foreground">
                              {o.hint}
                            </span>
                          )}
                        </Label>
                      </div>
                    );
                  })}
                </div>
              </fieldset>
            )}
          </form.Field>

          <form.Subscribe selector={(s) => [s.values.from, s.values.to] as const}>
            {([from, to]) => (
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium">Date range (optional)</legend>
                <div className="flex flex-wrap items-center gap-2">
                  <form.Field name="from">
                    {(field) => (
                      <DatePick
                        label="From"
                        value={field.state.value}
                        onChange={field.handleChange}
                      />
                    )}
                  </form.Field>
                  <form.Field name="to">
                    {(field) => (
                      <DatePick
                        label="To"
                        value={field.state.value}
                        onChange={field.handleChange}
                      />
                    )}
                  </form.Field>
                </div>
                {validateRange(from, to) && (
                  <p role="alert" className="text-sm text-destructive">
                    {validateRange(from, to)}
                  </p>
                )}
              </fieldset>
            )}
          </form.Subscribe>

          <form.Field name="fetchOlder">
            {(field) => (
              <div className="space-y-2">
                <div className="flex items-center gap-2">
                  <Switch
                    id="fetch-older"
                    checked={field.state.value}
                    onCheckedChange={field.handleChange}
                  />
                  <Label htmlFor="fetch-older">Fetch older history from the phone</Label>
                </div>
                {field.state.value && (
                  <p className="flex gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 p-2 text-xs">
                    <TriangleAlertIcon className="mt-0.5 size-4 shrink-0 text-amber-500" />
                    <span>
                      This is slow. The phone must stay online. WhatsApp gives old messages in small
                      parts, one request at a time.
                    </span>
                  </p>
                )}
              </div>
            )}
          </form.Field>

          <DialogFooter>
            <Button type="button" variant="ghost" onClick={() => onOpenChange(false)}>
              Cancel
            </Button>
            <form.Subscribe
              selector={(s) => [s.isSubmitting, validateRange(s.values.from, s.values.to)] as const}
            >
              {([submitting, rangeError]) => (
                <Button type="submit" disabled={submitting || !!rangeError}>
                  {submitLabel}
                </Button>
              )}
            </form.Subscribe>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

export function DatePick({
  label,
  value,
  onChange,
}: {
  label: string;
  value: Date | undefined;
  onChange: (d: Date | undefined) => void;
}) {
  const [open, setOpen] = useState(false);
  return (
    <div className="flex items-center gap-1">
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <Button type="button" variant="outline" size="sm" aria-label={`${label} date`}>
            <CalendarIcon data-icon="inline-start" />
            {label}: {value ? format(value, "yyyy-MM-dd") : "any"}
          </Button>
        </PopoverTrigger>
        <PopoverContent className="w-auto p-0" align="start">
          <Calendar
            mode="single"
            selected={value}
            captionLayout="dropdown"
            onSelect={(d) => {
              onChange(d);
              setOpen(false);
            }}
          />
        </PopoverContent>
      </Popover>
      {value && (
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={`Clear ${label} date`}
          onClick={() => onChange(undefined)}
        >
          <XIcon />
        </Button>
      )}
    </div>
  );
}
