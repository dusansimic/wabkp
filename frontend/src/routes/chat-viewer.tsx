import { timestampDate } from "@bufbuild/protobuf/wkt";
import { useInfiniteQuery, useQuery } from "@connectrpc/connect-query";
import { format } from "date-fns";
import {
  ArrowLeftIcon,
  BanIcon,
  BarChart3Icon,
  ContactIcon,
  DownloadIcon,
  FileTextIcon,
  HeadphonesIcon,
  ImageIcon,
  InfoIcon,
  MapPinIcon,
  MicIcon,
  PencilIcon,
  SmilePlusIcon,
  StickerIcon,
  VideoIcon,
  type LucideIcon,
} from "lucide-react";
import { type ReactNode, useLayoutEffect, useMemo, useRef } from "react";
import { Link, useParams } from "react-router";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { ChatKind, ChatService } from "@/gen/wabkp/v1/chat_pb";
import { type Message, MessageKind, MessageService, MediaState } from "@/gen/wabkp/v1/message_pb";
import { mediaUrl } from "@/lib/jobs";
import { chatTitle } from "@/lib/chats";
import {
  type Row,
  buildRows,
  flattenPages,
  kindLabel,
  mediaStateStyle,
  quoteSender,
  quoteText,
  reactionLabel,
  reactionTitle,
  senderColor,
  senderLabel,
} from "@/lib/messages";
import { formatBytes } from "@/lib/storage";
import { cn } from "@/lib/utils";

const PAGE_SIZE = 50;

const KIND_ICONS: Partial<Record<MessageKind, LucideIcon>> = {
  [MessageKind.IMAGE]: ImageIcon,
  [MessageKind.VIDEO]: VideoIcon,
  [MessageKind.PTV]: VideoIcon,
  [MessageKind.VOICE]: MicIcon,
  [MessageKind.AUDIO]: HeadphonesIcon,
  [MessageKind.DOCUMENT]: FileTextIcon,
  [MessageKind.STICKER]: StickerIcon,
  [MessageKind.LOCATION]: MapPinIcon,
  [MessageKind.CONTACT]: ContactIcon,
  [MessageKind.POLL]: BarChart3Icon,
  [MessageKind.REACTION]: SmilePlusIcon,
  [MessageKind.EDIT]: PencilIcon,
  [MessageKind.REVOKE]: BanIcon,
  [MessageKind.SYSTEM]: InfoIcon,
  [MessageKind.UNAVAILABLE]: BanIcon,
};

function parseChatId(raw: string | undefined): bigint | undefined {
  return raw && /^\d+$/.test(raw) ? BigInt(raw) : undefined;
}

export function ChatViewer() {
  const { id } = useParams();
  const chatId = parseChatId(id);
  if (chatId === undefined) {
    return <p className="text-destructive">Invalid chat.</p>;
  }
  return <Viewer chatId={chatId} />;
}

function Viewer({ chatId }: { chatId: bigint }) {
  const chat = useQuery(ChatService.method.getChat, { id: chatId });
  const messages = useInfiniteQuery(
    MessageService.method.listMessages,
    // An empty cursor means "start from the newest message".
    { chatId, limit: PAGE_SIZE, before: {} },
    {
      pageParamKey: "before",
      getNextPageParam: (last) => last.olderCursor,
    },
  );
  const list = useMemo(() => flattenPages(messages.data?.pages ?? []), [messages.data]);
  const isGroup = chat.data?.chat?.kind !== undefined && chat.data.chat.kind !== ChatKind.DM;
  const rows = useMemo(() => buildRows(list, isGroup), [list, isGroup]);

  // Scroll: to the bottom at the first load, and keep the position when older
  // messages are added on top.
  const scroller = useRef<HTMLDivElement>(null);
  const prevHeight = useRef<number | null>(null);
  const firstLoad = useRef(true);
  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el || rows.length === 0) return;
    if (firstLoad.current) {
      el.scrollTop = el.scrollHeight;
      firstLoad.current = false;
    } else if (prevHeight.current !== null) {
      el.scrollTop += el.scrollHeight - prevHeight.current;
    }
    prevHeight.current = null;
  }, [rows]);

  const loadOlder = () => {
    prevHeight.current = scroller.current?.scrollHeight ?? null;
    void messages.fetchNextPage();
  };

  const title = chat.data?.chat ? chatTitle(chat.data.chat) : "Chat";
  const backTo = chat.data?.chat ? `/accounts/${chat.data.chat.accountId}/chats` : "/accounts";

  return (
    <div className="flex h-[calc(100svh-7rem)] flex-col gap-3" data-testid="chat-viewer">
      <div className="flex items-center gap-3">
        <Button variant="ghost" size="icon" asChild aria-label="Back to chats">
          <Link to={backTo}>
            <ArrowLeftIcon />
          </Link>
        </Button>
        <div className="min-w-0">
          <h1 className="truncate text-xl font-semibold">{title}</h1>
          {chat.data && (
            <p className="text-xs text-muted-foreground">
              {chat.data.storedMessageCount.toLocaleString()} messages stored
            </p>
          )}
        </div>
      </div>
      {chat.error && <p className="text-destructive">Cannot load the chat: {chat.error.message}</p>}

      <div
        ref={scroller}
        className="flex-1 space-y-1 overflow-y-auto rounded-lg border bg-muted/30 p-3"
        data-testid="message-list"
      >
        {messages.isPending && (
          <div className="space-y-2">
            {Array.from({ length: 6 }, (_, i) => (
              <Skeleton key={i} className={cn("h-10 w-2/3", i % 2 === 1 && "ml-auto")} />
            ))}
          </div>
        )}
        {messages.error && (
          <p className="text-destructive">Cannot load messages: {messages.error.message}</p>
        )}
        {messages.hasNextPage && (
          <div className="flex justify-center pb-2">
            <Button
              variant="outline"
              size="sm"
              disabled={messages.isFetchingNextPage}
              onClick={loadOlder}
            >
              {messages.isFetchingNextPage ? "Loading..." : "Load older"}
            </Button>
          </div>
        )}
        {messages.data && !messages.hasNextPage && rows.length > 0 && (
          <p className="pb-2 text-center text-xs text-muted-foreground">Start of the chat</p>
        )}
        {messages.data && rows.length === 0 && (
          <p className="text-sm text-muted-foreground" data-testid="no-messages">
            No messages stored for this chat yet.
          </p>
        )}
        {rows.map((row) => (
          <MessageRow key={row.message.waId} row={row} />
        ))}
      </div>
    </div>
  );
}

function MessageRow({ row }: { row: Row }) {
  const { message: m } = row;
  return (
    <>
      {row.dayStart && (
        <div className="flex justify-center py-2">
          <Badge variant="secondary">{format(row.dayStart, "PPP")}</Badge>
        </div>
      )}
      <div className={cn("flex", m.fromMe ? "justify-end" : "justify-start")}>
        <div
          data-testid="bubble"
          data-from-me={m.fromMe}
          className={cn(
            "max-w-[80%] rounded-2xl px-3 py-1.5 text-sm shadow-sm",
            m.fromMe ? "rounded-br-sm bg-primary/20" : "rounded-bl-sm bg-card",
          )}
        >
          {row.showSender && (
            <div className={cn("text-xs font-medium", senderColor(m.senderJid))}>
              {senderLabel(m)}
            </div>
          )}
          {m.replyTo && (
            <div
              className="mb-1 rounded-md border-l-4 border-primary bg-muted/60 px-2 py-1 text-xs"
              data-testid="reply-quote"
            >
              <div className="font-medium">{quoteSender(m.replyTo)}</div>
              <div className="line-clamp-2 text-muted-foreground">{quoteText(m.replyTo)}</div>
            </div>
          )}
          <div className={cn(m.deleted && "opacity-70")}>
            <MessageBody m={m} />
          </div>
          {m.poll && m.poll.options.length > 0 && (
            <ul className="mt-1 list-disc pl-5 text-sm" data-testid="poll-options">
              {m.poll.options.map((o, i) => (
                <li key={i}>{o}</li>
              ))}
            </ul>
          )}
          {m.poll && m.poll.voters > 0 && (
            <p className="text-xs text-muted-foreground">{m.poll.voters} voted</p>
          )}
          {m.reactions.length > 0 && (
            <div className="mt-1 flex flex-wrap gap-1" data-testid="reactions">
              {m.reactions.map((r) => (
                <span
                  key={r.emoji}
                  title={reactionTitle(r)}
                  className="rounded-full bg-muted px-1.5 text-xs"
                >
                  {reactionLabel(r)}
                </span>
              ))}
            </div>
          )}
          <div className="mt-0.5 flex items-center justify-end gap-1.5 text-[10px] text-muted-foreground">
            {m.deleted && (
              <span className="italic" data-testid="deleted-mark">
                deleted
              </span>
            )}
            {m.edited && (
              <span
                className="italic"
                data-testid="edited-mark"
                title={m.editedAt ? format(timestampDate(m.editedAt), "PPpp") : undefined}
              >
                edited
              </span>
            )}
            <span>{m.ts ? format(timestampDate(m.ts), "HH:mm") : ""}</span>
          </div>
        </div>
      </div>
    </>
  );
}

function MessageBody({ m }: { m: Message }) {
  const Icon = KIND_ICONS[m.kind];
  if (m.media) {
    return <MediaPlaceholder m={m} Icon={Icon ?? FileTextIcon} />;
  }
  if (m.kind === MessageKind.TEXT) {
    return <p className="break-words whitespace-pre-wrap">{m.text}</p>;
  }
  // Other kinds: an icon and the label. The text (for example an emoji of a
  // reaction or a caption) goes below.
  return (
    <div>
      <div className="flex items-center gap-1.5 text-muted-foreground italic">
        {Icon && <Icon className="size-4" aria-hidden />}
        <span>{kindLabel(m.kind)}</span>
      </div>
      {m.text && <p className="break-words whitespace-pre-wrap">{m.text}</p>}
    </div>
  );
}

/** A stored file shows inline. The files come from /files/media/{id} (needs the session). */
function StoredMedia({ m, Icon }: { m: Message; Icon: LucideIcon }) {
  const media = m.media!;
  const src = mediaUrl(media.id);
  let body: ReactNode;
  switch (m.kind) {
    case MessageKind.IMAGE:
    case MessageKind.STICKER:
      body = (
        <img
          src={src}
          alt={kindLabel(m.kind)}
          loading="lazy"
          className={cn(
            "max-h-80 rounded-lg object-contain",
            m.kind === MessageKind.STICKER && "max-h-40",
          )}
          data-testid="media-image"
        />
      );
      break;
    case MessageKind.VIDEO:
    case MessageKind.PTV:
      body = (
        <video
          src={src}
          controls
          preload="metadata"
          className={cn(
            "max-h-80 rounded-lg",
            m.kind === MessageKind.PTV && "size-56 rounded-full object-cover",
          )}
          data-testid="media-video"
        />
      );
      break;
    case MessageKind.VOICE:
    case MessageKind.AUDIO:
      body = <audio src={src} controls preload="none" className="w-64" data-testid="media-audio" />;
      break;
    default:
      body = (
        <a
          href={mediaUrl(media.id, true)}
          download
          className="flex min-w-48 items-center gap-3 rounded-lg border bg-muted/50 p-3 hover:bg-muted"
          data-testid="media-download"
        >
          <Icon className="size-6 shrink-0 text-muted-foreground" aria-hidden />
          <div className="min-w-0 flex-1">
            <div className="truncate font-medium">{m.fileName || kindLabel(m.kind)}</div>
            <div className="truncate text-xs text-muted-foreground">
              {[media.mimetype, media.fileLength > 0n ? formatBytes(media.fileLength) : ""]
                .filter(Boolean)
                .join(" · ")}
            </div>
          </div>
          <DownloadIcon className="size-4 text-muted-foreground" aria-label="Download" />
        </a>
      );
  }
  return (
    <div className="space-y-1">
      {body}
      {m.text && <p className="break-words whitespace-pre-wrap">{m.text}</p>}
    </div>
  );
}

function MediaPlaceholder({ m, Icon }: { m: Message; Icon: LucideIcon }) {
  const media = m.media!;
  if (media.state === MediaState.STORED) return <StoredMedia m={m} Icon={Icon} />;
  const state = mediaStateStyle(media.state);
  return (
    <div className="space-y-1">
      <div
        className="flex min-w-48 items-center gap-3 rounded-lg border border-dashed bg-muted/50 p-3"
        data-testid="media-placeholder"
      >
        <Icon className="size-6 shrink-0 text-muted-foreground" aria-hidden />
        <div className="min-w-0 flex-1">
          <div className="truncate font-medium">{m.fileName || kindLabel(m.kind)}</div>
          <div className="truncate text-xs text-muted-foreground">
            {[media.mimetype, media.fileLength > 0n ? formatBytes(media.fileLength) : ""]
              .filter(Boolean)
              .join(" · ")}
          </div>
        </div>
        <Badge variant="outline" className={state.className} data-testid="media-state">
          {state.label}
        </Badge>
      </div>
      {m.text && <p className="break-words whitespace-pre-wrap">{m.text}</p>}
    </div>
  );
}
