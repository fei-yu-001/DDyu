import * as React from "react";

import { cn } from "@/shared/lib/cn";

const Textarea = React.forwardRef<HTMLTextAreaElement, React.ComponentProps<"textarea">>(
  ({ className, ...props }, ref) => (
    <textarea
      ref={ref}
      className={cn(
        "flex min-h-24 w-full resize-y rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#fffef5] px-3 py-2 text-xs font-sans leading-5 text-[#2c2c2c] shadow-[3px_3px_0px_#4ecdc4] transition-all placeholder:text-[#666666]/70 focus-visible:outline-none focus-visible:shadow-[3px_3px_0px_#ffd93d] focus-visible:translate-x-[1px] focus-visible:translate-y-[1px] disabled:cursor-not-allowed disabled:opacity-50",
        className,
      )}
      {...props}
    />
  ),
);
Textarea.displayName = "Textarea";

export { Textarea };
