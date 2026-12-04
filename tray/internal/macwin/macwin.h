// The Objective-C half of package macwin. Every function copies its string
// arguments and returns at once; the AppKit work runs later on the main
// queue, so no Go caller ever waits for the main thread. The one exception
// is macwin_choose_folder, which is a question to the person and returns
// with the answer.

void macwin_init(int debug);
void macwin_open(const char *key, const char *title, const char *url);
void macwin_message(const char *key, const char *html);

// macwin_choose_folder shows the panel that picks a folder and waits for
// it. It returns the folder's path, which the caller frees, or NULL when
// the panel was cancelled. It must not be called on the main thread's own
// behalf from inside an AppKit callback that holds it.
char *macwin_choose_folder(const char *message, const char *start);
