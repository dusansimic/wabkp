import { Card, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";

export function Placeholder({ title, phase }: { title: string; phase?: string }) {
  return (
    <Card>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        <CardDescription>{phase ? `Coming in phase ${phase}.` : "Nothing here."}</CardDescription>
      </CardHeader>
    </Card>
  );
}
