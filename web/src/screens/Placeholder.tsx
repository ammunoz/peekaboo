import { Card, EmptyState } from "../ui";
import { screenIcon } from "../icons";

export function PlaceholderScreen(props: { screen: string; title: string }) {
  return (
    <div class="view">
      <Card>
        <EmptyState
          icon={screenIcon(props.screen)}
          title={`${props.title} · not available yet`}
          text="This screen isn't built yet. It will appear here once it is available."
        />
      </Card>
    </div>
  );
}
