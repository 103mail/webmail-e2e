@M8 @rfc-16
Feature: People keep task lists together across Domains
  As people with accounts on different Domains
  We want to share a list of tasks, such as the groceries, with anyone on a Webmail Domain
  And every change any of us makes to reach all of us
  So that a shared list reads the same for everyone, and never leaves the system by email

  # These stories prove the tasks extension, §16 of the RFC. How a Domain
  # stores a list is ADR 25 in ../webmail-server/docs/adr/: only the owner's
  # Domain says what the list is and who is on it, any member's Domain sends
  # the tasks its people change, and every change is a revision that is kept.
  # Each person reads a list only through their own Domain's task API.

  Background:
    Given Alice and Ann have accounts on 103mail.com
    And Bob and Carol have accounts on example.com
    And Erin and Eddie have accounts on mail.acme.test

  @rfc-16.2 @rfc-16.3 @rfc-16.7
  Scenario: A list shared across three Domains reads the same for every member
    When Alice shares the list "Groceries" with Ann, Bob and Erin
    Then within 30 seconds every member of "Groceries" has it with the members Alice, Ann, Bob and Erin
    And Carol and Eddie have no task lists

    When Alice adds "Milk", "Bread" and "Eggs" to "Groceries"
    Then within 30 seconds every member of "Groceries" sees the tasks "Milk", "Bread" and "Eggs" in it

    # Any member changes any task, from their own Domain.
    When Bob adds "Coffee" to "Groceries"
    And Bob completes "Milk" in "Groceries"
    And Erin marks "Bread" in "Groceries" as important
    And Erin sets "Eggs" in "Groceries" due on 2026-12-24
    And Erin gives "Eggs" in "Groceries" the steps "Free range" and "A dozen"
    Then within 30 seconds every member of "Groceries" sees these tasks in it:
      | task   | done | important | due        | steps               |
      | Milk   | yes  | no        |            |                     |
      | Bread  | no   | yes       |            |                     |
      | Eggs   | no   | no        | 2026-12-24 | Free range, A dozen |
      | Coffee | no   | no        |            |                     |

    # My Day is each person's own and never crosses a Domain.
    When Bob adds "Coffee" in "Groceries" to his My Day
    Then Bob has only "Coffee" in his My Day
    And after 30 seconds Alice, Ann and Erin have nothing in their My Day
    And no email has left any Domain containing:
      | Groceries  |
      | Free range |
    And example.com holds accounts only for its own people
    And mail.acme.test holds accounts only for its own people

  @rfc-16.4
  Scenario: Changes made at the same moment end up the same everywhere, and a deleted task stays deleted
    Given Alice shared the list "Party" with Bob and Erin
    And Alice added "Milk", "Cake" and "Candles" to "Party"

    # A change carries when it was made. Bob's change is the later one, though
    # it is sent first, so it wins on every Domain whatever order they get
    # the two in.
    When Bob renames "Milk" in "Party" to "Oat milk", as changed 2 seconds after it was added
    And Alice renames "Milk" in "Party" to "Whole milk", as changed 1 second after it was added
    Then within 30 seconds every member of "Party" sees "Oat milk" and not "Whole milk" in it

    # Bob's deletion is held up on its way to mail.acme.test, where Erin
    # changes the task after it was deleted. The change does not bring it back.
    When mail.acme.test will refuse example.com's next envelope with 503 "server_error"
    And Bob deletes the task "Cake" from "Party"
    And Erin renames "Cake" in "Party" to "Lemon cake"
    Then within 120 seconds every member of "Party" sees the tasks "Oat milk" and "Candles" in it

  @rfc-16.5 @rfc-16.6
  Scenario: Someone added later gets the tasks as they are, completed ones included
    Given Alice shared the list "Hardware store" with Bob
    And Alice added "Screws", "Glue" and "Sandpaper" to "Hardware store"
    And Bob completed "Glue" in "Hardware store"
    And Bob deleted the task "Sandpaper" from "Hardware store"

    # Carol is on a Domain that already holds the list, Erin on one that
    # does not. Both get the tasks from Alice's Domain.
    When Alice shares the list "Hardware store" with Carol and Erin
    Then within 30 seconds every member of "Hardware store" has it with the members Alice, Bob, Carol and Erin
    And within 30 seconds every member of "Hardware store" sees these tasks in it:
      | task   | done |
      | Screws | no   |
      | Glue   | yes  |

  @rfc-16.5
  Scenario: A member who leaves no longer has the list, and gets nothing more of it
    Given Alice shared the list "Book club" with Ann, Bob and Erin
    And Alice added "Pick a book" to "Book club"

    When Erin leaves the list "Book club"
    Then Erin has no task lists
    And within 30 seconds every member of "Book club" has it with the members Alice, Ann and Bob

    When Bob adds "Book a room" to "Book club"
    Then within 30 seconds every member of "Book club" sees the tasks "Pick a book" and "Book a room" in it
    And after 30 seconds Erin has no task lists

  @rfc-16.2 @rfc-16.8
  Scenario: Only the owner renames, shares or deletes a list, and deleting it takes it from everyone
    Given Alice shared the list "Chores" with Bob and Erin
    And Alice added "Vacuum" to "Chores"

    When Bob tries to rename the list "Chores" to "Bob's chores"
    And Bob tries to share the list "Chores" with Carol
    Then both are refused with 403 "not_owner"
    And Carol has no task lists

    When Alice renames the list "Chores" to "House chores"
    Then within 30 seconds every member of "House chores" has it with the members Alice, Bob and Erin

    When Alice deletes the list "House chores"
    Then within 30 seconds Alice, Bob and Erin have no task lists

  @rfc-16.1 @rfc-16.5
  Scenario: Whoever cannot be reached is named to the owner at once, and never listed
    Given Pete has an account on acme.test
    And acme.test does not implement tasks
    And nobody called "nobody@example.com" has an account on example.com

    # acme.test does not advertise tasks, so Pete is refused before anything
    # is sent. example.com does not know the other address, so Alice is told
    # when it answers, and a new revision takes it off the list.
    When Alice shares the list "Camping" with Bob, Pete and "nobody@example.com"
    Then Pete is not added to "Camping"
    And Alice has a message from "mailer-daemon@103mail.com" naming "Camping" and Pete as unreachable
    And within 30 seconds Alice has "Sharing failed: Camping" naming "nobody@example.com" and the reason "unknown_recipient"
    And within 30 seconds every member of "Camping" has it with the members Alice and Bob
    And Pete has no task lists
    And the bounces exist only on 103mail.com: Bob never sees them
    And no email has left any Domain containing:
      | Camping |
    And acme.test received nothing from 103mail.com
